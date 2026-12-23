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
| `visa free`       | No visa required; no duration specified. Visa-free entry may still require a tourist card, an e-ticket, or an arrival card. |
| `visa on arrival` | A visa can be obtained on arrival. This includes routes where an e-visa is also available. |
| `eta`             | Electronic travel authorisation, such as ESTA (US), eTA (Canada or UK), eVisitor (Australia), or tourist registration (Seychelles). |
| `e-visa`          | Electronic visa or online visa approval required before travel. |
| `visa required`   | Visa required before travel. Also includes exit-entry permits for travel from China to Hong Kong or Macao. |
| `no admission`    | Entry not permitted. |
| `-1`              | Passport and destination are the same country (CSV only). |

## Updating the data

Run `make -C passport-index-parser upgrade` locally with Docker. The parser reads the public passport
catalog and one HTML page per passport (200 requests before retries). It checks all 198 destinations
on each page and stops on missing or duplicate rows or unrecognized requirements.
It checks four reference routes before the bulk download. If one fails, verify the current entry rules before
changing the expected values. A failed scrape leaves the previous dataset in place.

After a successful scrape, the parser stages all seven files before replacing the files in the repository
root. It archives the previous files in `history/YYYY-MM-DD/`, using `-02`, `-03`, and so on for additional
runs on the same day. A failed replacement rolls back; if the process is killed mid-replacement, the next
run restores the previous files first. Wait until the command exits successfully before consuming the new set.

Requests are sequential, at least two seconds apart. Retries after HTTP 429 respect `Retry-After`.
The parser does not retry HTTP 403; the machine running it must have access to the public HTML pages.
After an interruption, rerun the same command to resume from `.passport-index-progress.jsonl`.
The parser saves complete passport pages, reloads the three reference pages on every run, and removes the
progress file after a successful export. A run must finish within 24 hours of its recorded start time.
If the file is older, has no start time, or is incompatible with the current parser, move it aside while
the parser is stopped and run the command again to start a fresh snapshot.

## Source & License

The [MIT License](LICENSE) applies only to this project's source code, not to the datasets.

The datasets are generated from publicly accessible information on [Passport Index](https://www.passportindex.org/).
This project claims no ownership of third-party data and grants no additional rights to third-party content.
Users are responsible for ensuring that their use of the data complies with applicable laws and respects
third-party rights.

## Disclaimer

This is an independent, unofficial project. It is not affiliated with, endorsed by, or sponsored by
Passport Index or Arton Capital.

The data is collected automatically and provided "as is", without warranties of accuracy, completeness,
or timeliness. Entry requirements may change without notice. Always verify them with the relevant
government authorities before travelling.

## Content Removal

If you believe that content in this repository infringes your rights, please
[open an issue](https://github.com/imorte/passport-index-data/issues) identifying the material and
explaining your concern. Issues are public, so please do not include sensitive information.
The maintainer will review requests promptly.
