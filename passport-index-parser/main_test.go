package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/html"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func reply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

var quietLog = log.New(io.Discard, "", 0)

func testSource(fn transportFunc) *passportSource {
	return &passportSource{client: &http.Client{Transport: fn}}
}

func fixturePage(slug, rows string) string {
	return fmt.Sprintf(`<link rel="canonical" href="https://www.passportindex.org/passport/%s/">
<table id="psprt-dashboard-table"><tr><th>Country</th><th>Visa requirements</th></tr>%s</table>`, slug, rows)
}

func fixtureRule(code, rule, days string) string {
	stay := ""
	if days != "" {
		stay = ` <span class="vdays">` + days + `</span>`
	}
	return fmt.Sprintf(`<tr class="show-tr voa"><td><span class="flag-icon flag-icon-%s"></span></td>
<td><div class="ebutton"><span class="text"><span class="vrules">%s</span>%s</span>
<span><a href="https://link.passportindex.org/">Apply now</a></span></div></td></tr>`, code, rule, stay)
}

func TestPassportPagePreservesStatusAndDays(t *testing.T) {
	const slug = "united-kingdom"
	rows := fixtureRule("cn", "visa-free (EASE)", "30") +
		fixtureRule("th", "Arrival Card", "30") +
		fixtureRule("sc", "tourist registration", "90") +
		fixtureRule("sr", "tourist card", "90") +
		fixtureRule("kh", "eVisa · free <b>visa on arrival</b>", "14") +
		fixtureRule("bh", "eVisa · visa on arrival", "30") +
		fixtureRule("cd", "eVisa (fast track)", "7") +
		fixtureRule("lr", "eVisa on arrival", "") +
		fixtureRule("xk", "visa required", "") +
		fixtureRule("ps", "not admitted", "") +
		fixtureRule("hk", "eTA", "90") +
		fixtureRule("mo", "visa-free", "")
	want := map[string]visaInfo{
		"CN": {"visa free", 30}, "TH": {"visa free", 30}, "SC": {"eta", 90}, "SR": {"visa free", 90},
		"KH": {"visa on arrival", 14}, "BH": {"visa on arrival", 30}, "CD": {"e-visa", 7},
		"XK": {"visa required", 0}, "PS": {"no admission", 0}, "HK": {"eta", 90}, "MO": {"visa free", 0}, "LR": {"e-visa", 0},
	}
	known := map[string]struct{}{"GB": {}}
	for code := range want {
		known[code] = struct{}{}
	}
	source := testSource(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/passport/united-kingdom/" {
			t.Fatalf("unexpected page request: %s %s", req.Method, req.URL)
		}
		return reply(http.StatusOK, fixturePage(slug, rows)), nil
	})
	got, err := source.passport(t.Context(), "GB", slug, known, quietLog)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("requirements = %v, %v; want %v", got, err, want)
	}
}

func TestPassportCanonicalWithDoubleSlash(t *testing.T) {
	const slug = "bosnia-and-herzegovina"
	known := map[string]struct{}{"BA": {}, "FR": {}}
	page := fixturePage(slug, fixtureRule("fr", "visa-free", "90"))
	source := testSource(func(*http.Request) (*http.Response, error) {
		return reply(http.StatusOK, strings.Replace(page, "/passport/", "//passport/", 1)), nil
	})
	row, err := source.passport(t.Context(), "BA", slug, known, quietLog)
	if err != nil || row["FR"] != (visaInfo{"visa free", 90}) {
		t.Fatalf("BA → FR = %v, %v", row["FR"], err)
	}
}

func TestPassportRejectsBrokenPages(t *testing.T) {
	const slug = "united-kingdom"
	known := map[string]struct{}{"GB": {}, "FR": {}, "CN": {}}
	row := fixtureRule("fr", "visa-free", "90")
	for _, tc := range []struct{ name, body, problem string }{
		{"wrong passport", fixturePage("france", row), "canonical URL"},
		{"wrong passport with double slash", strings.Replace(fixturePage("france", row), "/passport/", "//passport/", 1), "canonical URL"},
		{"wrong host with double slash", strings.Replace(fixturePage(slug, row), "www.passportindex.org/", "example.org//", 1), "canonical URL"},
		{"extra path separator", strings.Replace(fixturePage(slug, row), "/passport/", "/passport//", 1), "canonical URL"},
		{"missing table", `<link rel="canonical" href="https://www.passportindex.org/passport/united-kingdom/">`, "no visa requirements table"},
		{"incomplete", fixturePage(slug, row), "found 1 of 2"},
		{"duplicate", fixturePage(slug, row+row), "duplicate destination FR"},
		{"unknown destination", fixturePage(slug, row+fixtureRule("zz", "visa-free", "")), `unexpected destination "ZZ"`},
		{"self pair", fixturePage(slug, row+fixtureRule("gb", "visa-free", "")), `unexpected destination "GB"`},
		{"unrecognized status", fixturePage(slug, row+fixtureRule("cn", "free admission", "")), `CN: unknown visa status "free admission"`},
		{"unknown combined status", fixturePage(slug, row+fixtureRule("cn", "preapproval required · visa on arrival", "")), `CN: unknown visa status "preapproval required · visa on arrival"`},
		{"unrecognized combination", fixturePage(slug, row+fixtureRule("cn", "eVisa · eTA · visa on arrival", "")), `CN: unknown visa status "eVisa · eTA · visa on arrival"`},
		{"missing status", fixturePage(slug, row+fixtureRule("cn", " ", "")), `CN: unknown visa status ""`},
		{"invalid days", fixturePage(slug, row+fixtureRule("cn", "visa-free", "30–90")), "CN: invalid stay duration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := html.Parse(strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			_, err = parsePassport(doc, "/passport/"+slug+"/", "GB", known, quietLog)
			if err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("error = %v; want %q", err, tc.problem)
			}
		})
	}
}

func TestPassportCatalogUsesSiteSlugs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const catalog = `<select id="qvc-pass"><option value="">Select passport...</option>
<option value="tr" data-slug="türkiye">Türkiye</option>
<option value="ci" data-slug="cote-d&#39;ivoire-(ivory-coast)">Cote d'Ivoire</option></select>`
		const slug = "cote-d'ivoire-(ivory-coast)"
		known := map[string]struct{}{"CI": {}, "TR": {}}
		source := testSource(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case catalogPath:
				return reply(http.StatusOK, catalog), nil
			case "/passport/" + slug + "/":
				return reply(http.StatusOK, fixturePage("cote-d%27ivoire-(ivory-coast)", fixtureRule("tr", "eVisa", ""))), nil
			default:
				return nil, fmt.Errorf("unexpected path %s", req.URL)
			}
		})
		slugs, err := source.catalog(t.Context(), known)
		if err != nil || slugs["CI"] != slug || slugs["TR"] != "türkiye" {
			t.Fatalf("catalog = %v, %v", slugs, err)
		}
		row, err := source.passport(t.Context(), "CI", slugs["CI"], known, quietLog)
		if err != nil || row["TR"] != (visaInfo{"e-visa", 0}) {
			t.Fatalf("CI → TR = %v, %v", row["TR"], err)
		}
	})
}

func TestPageRequestRetriesAndRespectsServerCooldown(t *testing.T) {
	for _, date := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			var retryAt time.Time
			source := testSource(func(req *http.Request) (*http.Response, error) {
				attempts++
				switch attempts {
				case 1:
					return nil, context.DeadlineExceeded
				case 2:
					retryAt = time.Now().Add(12 * time.Second)
					resp := reply(http.StatusTooManyRequests, "rate limited")
					after := "12"
					if date {
						after = retryAt.UTC().Format(http.TimeFormat)
					}
					resp.Header.Set("Retry-After", after)
					return resp, nil
				case 3:
					if time.Now().Before(retryAt) {
						t.Fatal("retried before Retry-After elapsed")
					}
					return reply(http.StatusBadGateway, "gateway unavailable"), nil
				default:
					return reply(http.StatusOK, fixturePage("united-kingdom", fixtureRule("fr", "visa-free", "90"))), nil
				}
			})
			row, err := source.passport(t.Context(), "GB", "united-kingdom", map[string]struct{}{"GB": {}, "FR": {}}, quietLog)
			if err != nil || row["FR"] != (visaInfo{"visa free", 90}) {
				t.Fatalf("lookup after transient errors: row=%v err=%v", row, err)
			}
		})
	}
}

func TestPageRequestStopsOnForbidden(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		source := testSource(func(*http.Request) (*http.Response, error) {
			attempts++
			return reply(http.StatusForbidden, "access denied"), nil
		})
		_, err := source.catalog(t.Context(), map[string]struct{}{"GB": {}})
		if err == nil || !strings.Contains(err.Error(), "HTTP 403") || attempts != 1 {
			t.Fatalf("attempts=%d err=%v; expected HTTP 403 without retries", attempts, err)
		}
	})
}

func TestPageRequestExhaustsRetriesOnRepeatedRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		var lastRequest time.Time
		source := testSource(func(*http.Request) (*http.Response, error) {
			if attempts > 0 && time.Since(lastRequest) < 10*time.Minute {
				t.Fatal("retried before Retry-After elapsed")
			}
			attempts++
			lastRequest = time.Now()
			resp := reply(http.StatusTooManyRequests, "rate limited")
			resp.Header.Set("Retry-After", "600")
			return resp, nil
		})
		_, err := source.catalog(t.Context(), map[string]struct{}{"GB": {}})
		if err == nil || !strings.Contains(err.Error(), "HTTP 429") || attempts != 4 || time.Since(lastRequest) != 0 {
			t.Fatalf("attempts=%d time since last request=%s err=%v", attempts, time.Since(lastRequest), err)
		}
	})
}
