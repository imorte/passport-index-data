package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
)

const (
	siteHost        = "www.passportindex.org"
	catalogPath     = "/travel-visa-checker/"
	requestInterval = 2 * time.Second
	maxPageBytes    = 2 << 20
)

// A source is used sequentially, including the catalog, control pages and retries.
type passportSource struct {
	client *http.Client
	next   time.Time
}

func (s *passportSource) get(ctx context.Context, path string) (*html.Node, error) {
	address := (&url.URL{Scheme: "https", Host: siteHost, Path: path}).String()
	for attempt := 0; ; attempt++ {
		if err := waitUntil(ctx, s.next); err != nil {
			return nil, err
		}
		s.next = time.Now().Add(requestInterval)
		doc, status, after, err := s.request(ctx, address)
		if err == nil {
			return doc, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt < 3 {
			if wait := retryDelay(status, err, attempt, after); wait > 0 {
				s.next = time.Now().Add(wait)
				log.Printf("%s: %v; retrying in %s", path, err, wait)
				continue
			}
		}
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
}

func (s *passportSource) request(ctx context.Context, address string) (*html.Node, int, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	req.Header.Set("User-Agent", "passport-index-data")
	req.Header.Set("Accept", "text/html")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var after time.Duration
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			after = retryAfter(resp.Header.Get("Retry-After"))
		}
		return nil, resp.StatusCode, after, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body := &io.LimitedReader{R: resp.Body, N: maxPageBytes + 1}
	doc, err := html.Parse(body)
	if err == nil && body.N == 0 {
		err = fmt.Errorf("HTML exceeds %d bytes", maxPageBytes)
	}
	return doc, resp.StatusCode, 0, err
}

func waitUntil(ctx context.Context, deadline time.Time) error {
	if wait := time.Until(deadline); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

func retryDelay(status int, err error, attempt int, after time.Duration) time.Duration {
	backoff := requestInterval << attempt
	switch status {
	case http.StatusTooManyRequests:
		if after > 0 {
			return max(requestInterval, after)
		}
		return 30 * time.Second
	case http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return max(backoff, after)
	case 0, http.StatusOK:
		var netErr net.Error
		if (errors.As(err, &netErr) && netErr.Timeout()) ||
			errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
			errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) {
			return backoff
		}
	}
	return 0
}

func retryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil {
		return time.Until(until)
	}
	return 0
}

func (s *passportSource) catalog(ctx context.Context, known map[string]struct{}) (map[string]string, error) {
	doc, err := s.get(ctx, catalogPath)
	if err != nil {
		return nil, err
	}
	selectNode := elementByID(doc, "select", "qvc-pass")
	if selectNode == nil {
		return nil, fmt.Errorf("%s: missing passport selector", catalogPath)
	}
	slugs := make(map[string]string, len(known))
	used := make(map[string]string, len(known))
	for n := range selectNode.Descendants() {
		if n.Type != html.ElementNode || n.Data != "option" {
			continue
		}
		code := strings.ToUpper(attr(n, "value"))
		if code == "" {
			continue // selector placeholder
		}
		if _, ok := known[code]; !ok {
			return nil, fmt.Errorf("%s: unknown passport code %q", catalogPath, code)
		}
		slug := attr(n, "data-slug")
		if slug == "" || slug == "." || slug == ".." || strings.ContainsAny(slug, "/\\") {
			return nil, fmt.Errorf("%s: invalid slug %q for %s", catalogPath, slug, code)
		}
		if slugs[code] != "" || used[slug] != "" {
			return nil, fmt.Errorf("%s: duplicate passport code or slug: %s %q", catalogPath, code, slug)
		}
		slugs[code], used[slug] = slug, code
	}
	if len(slugs) != len(known) {
		return nil, fmt.Errorf("%s: found %d of %d passport links", catalogPath, len(slugs), len(known))
	}
	return slugs, nil
}

func (s *passportSource) passport(ctx context.Context, from, slug string, known map[string]struct{}, logger *log.Logger) (map[string]visaInfo, error) {
	path := "/passport/" + slug + "/"
	doc, err := s.get(ctx, path)
	if err != nil {
		return nil, err
	}
	rows, err := parsePassport(doc, path, from, known, logger)
	if err != nil {
		return nil, fmt.Errorf("%s (%s): %w", from, path, err)
	}
	return rows, nil
}

func parsePassport(doc *html.Node, path, from string, known map[string]struct{}, logger *log.Logger) (map[string]visaInfo, error) {
	var canonical string
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Data == "link" && attr(n, "rel") == "canonical" {
			canonical = attr(n, "href")
			break
		}
	}
	u, err := url.Parse(canonical)
	// Some pages publish //passport/... in the canonical link.
	if err != nil || u.Scheme != "https" || u.Host != siteHost ||
		(u.Path != path && strings.TrimPrefix(u.Path, "/") != path) {
		return nil, fmt.Errorf("unexpected canonical URL %q", canonical)
	}
	table := elementByID(doc, "table", "psprt-dashboard-table")
	if table == nil {
		return nil, errors.New("no visa requirements table")
	}
	row := make(map[string]visaInfo, len(known)-1)
	for n := range table.Descendants() {
		if n.Type != html.ElementNode || n.Data != "tr" || !hasClass(n, "show-tr") {
			continue
		}
		var dest string
		var rule, stay *html.Node
		for cell := range n.Descendants() {
			if cell.Type != html.ElementNode || cell.Data != "span" {
				continue
			}
			for class := range strings.FieldsSeq(attr(cell, "class")) {
				switch {
				case strings.HasPrefix(class, "flag-icon-") && len(class) == len("flag-icon-xx"):
					if dest != "" {
						return nil, errors.New("multiple destination flags in one row")
					}
					dest = strings.ToUpper(strings.TrimPrefix(class, "flag-icon-"))
				case class == "vrules":
					if rule != nil {
						return nil, fmt.Errorf("%s: multiple visa status fields", dest)
					}
					rule = cell
				case class == "vdays":
					if stay != nil {
						return nil, fmt.Errorf("%s: multiple stay duration fields", dest)
					}
					stay = cell
				}
			}
		}
		if _, ok := known[dest]; !ok || dest == from {
			return nil, fmt.Errorf("unexpected destination %q", dest)
		}
		if _, duplicate := row[dest]; duplicate {
			return nil, fmt.Errorf("duplicate destination %s", dest)
		}
		raw := nodeText(rule)
		status := normalizeStatus(raw)
		if !validStatus(status) {
			return nil, fmt.Errorf("%s: unknown visa status %q", dest, raw)
		}
		vi := visaInfo{Status: status}
		if stay != nil {
			value := nodeText(stay)
			days, err := strconv.Atoi(value)
			if err != nil || days <= 0 {
				return nil, fmt.Errorf("%s: invalid stay duration %q", dest, value)
			}
			vi.Days = days
		}
		row[dest] = vi
		logger.Printf("from=%s to=%s text=%q status=%q days=%d", from, dest, raw, vi.Status, vi.Days)
	}
	if len(row) != len(known)-1 {
		return nil, fmt.Errorf("incomplete table: found %d of %d destinations", len(row), len(known)-1)
	}
	return row, nil
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key && a.Namespace == "" {
			return a.Val
		}
	}
	return ""
}

func elementByID(doc *html.Node, tag, id string) *html.Node {
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Data == tag && attr(n, "id") == id {
			return n
		}
	}
	return nil
}

func hasClass(n *html.Node, class string) bool {
	for s := range strings.FieldsSeq(attr(n, "class")) {
		if s == class {
			return true
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	if n == nil {
		return ""
	}
	if child := n.FirstChild; child != nil && child.Type == html.TextNode && child.NextSibling == nil {
		return strings.TrimSpace(child.Data)
	}
	var text strings.Builder
	for child := range n.Descendants() {
		if child.Type == html.TextNode {
			text.WriteString(child.Data)
		}
	}
	return strings.TrimSpace(text.String())
}
