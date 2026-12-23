# Passport Index Data

Travel visa requirements for 199 countries, covering all 39,402 passport–destination pairs between different countries.

Last updated: **23 December 2026**.

For data through 2025, see the [historical dataset](https://github.com/ilyankou/passport-index-dataset).

## Files

The same requirements are available in one JSON file and six CSV files. The CSVs use full country names,
ISO 3166-1 alpha-2 codes (two letters), or ISO 3166-1 alpha-3 codes (three letters).

| File                             | Format               | Country identifiers |
|----------------------------------|----------------------|---------------------|
| `passport-index.json`            | JSON (nested object) | ISO-2               |
| `passport-index-matrix.csv`      | Matrix               | Full country names  |
| `passport-index-matrix-iso2.csv` | Matrix               | ISO-2 codes         |
| `passport-index-matrix-iso3.csv` | Matrix               | ISO-3 codes         |
| `passport-index-tidy.csv`        | Tidy (long)          | Full country names  |
| `passport-index-tidy-iso2.csv`   | Tidy (long)          | ISO-2 codes         |
| `passport-index-tidy-iso3.csv`   | Tidy (long)          | ISO-3 codes         |

**Matrix format** - first column is the passport (origin), each remaining column is a destination.

**Tidy format** - three columns: `Passport` (from), `Destination` (to), `Requirement`.

**JSON format** - nested object keyed by uppercase ISO-2 codes, for example:
`{ "US": { "GB": { "status": "eta", "days": 180 } } }`.
The optional `days` field gives the permitted stay when the source specifies one, including for visas and travel authorisations.
JSON omits same-country pairs.

## Values

CSV files show the number of days only for visa-free stays. For all other requirements they show the status, even when JSON includes `days`.

| CSV value         | Meaning |
|-------------------|---------|
| `7`–`360`         | Number of visa-free days. JSON stores `status: "visa free"` and the number in `days`. |
| `visa free`       | No visa required; no duration specified. Visa-free entry may still require registration, an e-ticket, or an arrival card. |
| `visa on arrival` | A visa can be obtained on arrival. This includes routes where an e-visa is also available. |
| `eta`             | Electronic travel authorisation, such as ESTA (US), eTA (Canada or UK), or eVisitor (Australia). |
| `e-visa`          | Electronic visa or online visa approval required before travel. |
| `visa required`   | Visa required before travel. Also includes exit-entry permits for travel from China to Hong Kong or Macao. |
| `no admission`    | Entry not permitted. |
| `-1`              | Passport and destination are the same country (CSV only). |

## Updating the data

Run `make -C passport-index-parser upgrade` locally with Docker. After a successful scrape, the parser
moves the previous files to `history/YYYY-MM-DD/` and writes the new files to the repository root.
It reads the public passport catalog and one HTML page per passport (200 requests before retries),
instead of querying each route separately. It checks all
198 destinations on each page and stops on missing or duplicate rows or unrecognized requirements.
It checks four reference routes before the bulk download. If one fails, verify the current entry rules before
changing the expected values. A failed scrape leaves the previous dataset in place.

Requests are sequential, at least two seconds apart. Retries after HTTP 429 respect `Retry-After`.
The parser does not retry HTTP 403; the machine running it must have access to the public HTML pages.
After an interruption, rerun the same command to resume from `.passport-index-progress.jsonl`.
The parser saves complete passport pages, reloads the three reference pages on every run, and removes the
progress file after a successful export. Move the file aside while the parser is stopped to start over,
including when it was written by the old pair-by-pair parser.

## Source & License

Data from [passportindex.org](https://www.passportindex.org).

Licensed under [MIT](LICENSE).
