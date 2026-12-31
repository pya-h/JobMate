# JobMate

**JobMate** is a local-first, deterministic-first job discovery, tailoring, and application engine written in pure Go (`CGO_ENABLED=0`). It uses standard algorithms, ATS APIs, HTML/JSON-LD extraction, and PostgreSQL full-text indexing wherever possible—reserving LLMs strictly for high-signal reasoning, phrasing, and ambiguous eligibility checks.

> **Version:** `0.1.0-dev` (**v1 MVP** — standalone CLI, single-owner HTTP/SSE server, and embedded 4-view web UI)

---

## Core Design Principles

- **Deterministic before AI:** Zero-token ATS polling, SimHash deduplication, Aho-Corasick skill/cliché matching, section-weighted BM25F ranking, Skill-DAG coverage, and deterministic QA checks run before any LLM call.
- **Pure Go static binary:** Builds with `CGO_ENABLED=0` and ships an embedded static web frontend via Go `embed.FS` (no Node build step or desktop WebView runtime required).
- **Multi-user-ready workspaces:** Data is isolated per slug under `workspaces/<user_slug>/{kb,config,state,output}` and scoped by `user_id` in PostgreSQL (`jackc/pgx/v5`, raw SQL with versioned migrations). Most local commands also degrade cleanly to workspace JSON state when no database is configured.
- **Honest, ATS-optimized, human-sounding output:** Tailored resumes keep `data-kb-ref` provenance pointing back to your knowledge base, pass a `0–100` ATS scorecard and `pdfcpu` reading-order check, and run through a 4-layer self-improving humanizer that learns from your edits.
- **Strict safety & policy boundaries:**
  - Never solves, clicks through, or bypasses CAPTCHAs, Turnstile, or anti-bot challenges (no browser stealth plugins).
  - Never auto-checks "own words / no AI" attestations—leaves them unchecked and hands off with `handoff.json`.
  - Never uses raw username/password login for LinkedIn or employer portals.
  - Never stores secrets in `config.toml` or echoes secret values in logs or errors.
  - Never blocks a batch when one job hits a gate; writes `handoff.json` and continues to the next role.

---

## Project Sections

| Section | Packages | What It Does |
| --- | --- | --- |
| **Core Domain & Ports** | `internal/domain`, `internal/ports`, `internal/workspace`, `internal/config`, `internal/netguard` | Typed domain structs, exhaustive enums and errors, path-confined multi-user workspace resolver, strict `config.toml` loader (rejects unknown keys and accidental inline secrets), SSRF-safe outbound HTTP client/redirect guards, and coarse value-only compute seams. |
| **Application Orchestration** | `internal/app` | Headless service layer coordinating KB collection, portfolio mining, source registry, job evaluation, company OSINT, form capture, tailoring, QA audits, apply batches, reports, and prep generation across CLI and HTTP/SSE. |
| **Single-Job Fetcher** | `internal/fetch` | Direct ATS JSON API and HTML/JSON-LD single-posting fetcher feeding the single-URL pipeline and `why` inspection. |
| **PostgreSQL Store & Backups** | `internal/store`, `internal/store/migrations`, `internal/store/backup` | `pgxpool` connection setup, versioned SQL migrations, `users` + `workspace_locks` leases, and streaming `.tar.zst` (Zstandard JSONL) or `.json` export/import with `merge` or `replace` modes. |
| **Knowledge Base & Ingestion** | `internal/kb`, `internal/pdfextract` | Incremental `.md`/`.html`/`.txt`/`.pdf` compiler using BLAKE3 chunk hashing (`<100 ms` warm load) and stateless pure-Go PDF text extraction (`pdfcpu`), LinkedIn CSV / JSON Resume importer, `kb lint`, dual-mode Q&A (`pending_questions`), and 3-path ingestion (`collect`, file-by-file staging, and hardened `.zip` upload with zip-slip/symlink/PDF-header/size guards). |
| **Facts & Portfolio Mining** | `internal/kb/addfact`, `internal/kb/miner` | `add-fact` router for preferences, answer-bank items, learned facts, proud projects, and complex problems. Incremental miner scans linked GitHub/GitLab repos (ETag-cached) and high-signal commit histories (`fix:`, `fix(...)`, `[FIX]`, `perf:`, `race`, `deadlock`, etc.) while skipping typo/lockfile commits. |
| **AI Router, Privacy & Council** | `internal/ai/{provider,cli_agent,redact,router,bench,council}` | OpenAI-compatible client (OpenRouter, Groq, Cloudflare Workers AI, Gemini, GitHub Models, NVIDIA NIM, OpenAI, Strata, Ollama, LM Studio, vLLM, llama.cpp), sandboxed CLI agent adapters (OpenCode, Gemini CLI), reversible PII redaction for cloud calls, dynamic free-model discovery, quota ledger + `429` failover + permanent session disable on region/ToS `403`, BLAKE3 prompt cache, Thompson-sampling `providers bench`, and multi-proposer/judge Council Mode. |
| **Discovery & Source Registry** | `internal/sources/{registry,adapters,snowball,packs,discoverweb}`, `internal/compute` | Postgres-backed source registry with EWMA health scores, ETag/`304` polling, per-host rate limiting, and `robots.txt` compliance. Zero-token adapters for Greenhouse, Ashby, Lever, Workable, SmartRecruiters, Recruitee, Personio, Workday CXS, BambooHR/Breezy/Pinpoint, Remotive, RemoteOK, Himalayas, Jobicy, Arbeitnow, WeWorkRemotely RSS, HN Algolia, generic JSON-LD/`__NEXT_DATA__`/CSS extractors, opt-in `exec_jsonl` plugins, URL snowballing, Common Crawl CDX seeding, checksum-verified data packs, periodic web source discovery/pruning, and 64-bit SimHash + 4-band LSH deduplication. |
| **Scoring, Triage & Explanations** | `internal/compute`, `internal/filter` | HTML cleaner, word-boundary-guarded Aho-Corasick lexicon matcher, Skill Ontology DAG, pure-Go language detection (`go-py3langid`), section-weighted BM25F ranker, scam/staffing-agency detectors, tri-state eligibility triage (`ELIGIBLE` / `INELIGIBLE` / `NEEDS_DEEP_RESEARCH`), `why` breakdowns, and `digest`. |
| **Search Router, OSINT & Forms** | `internal/search`, `internal/osint`, `internal/form`, `internal/browser/cdp` | Local-first search router (SearXNG → Serper → Tavily → Brave → Jina → HN Algolia), `go-trafilatura` + BM25 passage selection for per-fact-TTL `CompanyIntelBrief` records, plain-CDP `go-rod` wrapper (no stealth), 3-layer ATS form capture (JSON API/HTML → CDP DOM → SPA XHR), country dropdown canary (collision-safe ISO + Jaro-Winkler matching), gate detectors (CAPTCHA, login, email code, own-words), and smart answer grounding. |
| **Tailoring, Humanizer & QA** | `internal/deliver/{plan,render,humanize}`, `internal/qa` | Bullet-AST selection plan, semantic single-column ATS `resume.html` / `cover-letter.html`, binary-search CSS scale balancer for 1-page PDF printing, 4-layer humanizer (Unicode sanitizer, AI cliché/cadence detector, `VoiceProfile` surgical rewrites, edit-diff learner), `never_claims`/metric provenance checks, cross-company leak guards, `pdfcpu` reading-order verification, and `0–100` ATS scorecard. |
| **Apply Modes, Reports & Prep** | `internal/apply`, `internal/prep` | Enforces `prepare_only` (default), `confirm_each`, and opt-in `full_auto` with daily caps, company cooldowns, and duplicate guards. Handles atomic `pending/` → `applied/` / `archive/` transitions, `submission-receipt.png`, timestamped run reports (`.md` + `.json`), and offline interactive practice tutorials (`prep-app/index.html` + `study-guide.md`). |
| **Server, Embedded UI & CLI** | `internal/api`, `ui/`, `internal/cli`, `cmd/jobmate` | Cobra CLI (`jobmate ...`), stdlib `net/http` REST JSON + SSE server (`jobmate serve` / `jobmate ui`) with Bearer auth + Origin/CSRF enforcement on non-loopback binds, and zero-build 4-view static web UI with customizable themes/accents/density/motion, drag-and-drop KB uploads, OSINT/form inspection, visual `Why`/ATS scorecards, AI token telemetry, and keyboard shortcuts. |

---

## Versions & Roadmap

| Release | Scope | Status |
| --- | --- | --- |
| **v1 (`0.1.0-dev` — MVP)** | Full standalone CLI, PostgreSQL 18 schema + streaming `.tar.zst`/`.json` backups, 3-path KB ingestion, portfolio/commit miner, AI router + Council Mode, zero-token discovery + packs + web refresh, deterministic scoring/triage/`why`/`digest`, OSINT + layered form capture + country canary, ATS tailoring + 4-layer self-improving humanizer + QA, apply executor + reports + offline `prep`, and single-owner HTTP/SSE server with the 4-view embedded web UI (`Workspace, KB & Memory`, `Discover & Jobs`, `Run & Deliverables`, `Help & CLI Catalog`). | **Implemented** |
| **v2 (Planned)** | Expanded web views (Kanban pipeline board, interactive `data-kb-ref` provenance hover, Socratic `own-words` co-writer, analytics) and an optional browser prefill companion consuming `handoff.json`. | Planned |
| **v3 (Planned)** | Background scheduler daemon, Telegram/webhook notifiers, user-authorized OAuth2/IMAP verification-email sync, multi-user login/JWT auth, and MCP integration. | Planned |

---

## Prerequisites

- **Go** `1.26.0+` (pure Go static builds use `CGO_ENABLED=0`; race-detector tests use `CGO_ENABLED=1` with a C compiler).
- **PostgreSQL 18** *(recommended; Docker Compose file included)*. Without `JOBMATE_DATABASE_URL`, commands fall back to local JSON workspace files where supported (`db export`/`import` require PostgreSQL).
- **Chromium or Google Chrome** *(optional)*: required only for headless PDF rendering (`resume.pdf` / `cover-letter.pdf`), Layer-2/3 SPA form capture, and browser form submission.
- **Optional developer tools:** `golangci-lint` and Uber `nilaway` (`go install go.uber.org/nilaway/cmd/nilaway@latest`).

---

## Setup

### 1. Build the binary

```bash
make build
# Produces static CGO_ENABLED=0 binary at ./bin/jobmate
```

### 2. Start PostgreSQL (optional but recommended)

Using Docker Compose:

```bash
docker compose up -d postgres
```

Set `JOBMATE_DATABASE_URL` in your shell or a local `.env` file (automatically loaded by JobMate; never commit `.env`):

```bash
export JOBMATE_DATABASE_URL="postgres://jobmate:jobmate@127.0.0.1:5432/jobmate?sslmode=disable"
```

### 3. Initialize your workspace and Knowledge Base

```bash
./bin/jobmate init
./bin/jobmate kb init
./bin/jobmate status
```

This creates:

```text
workspaces/default/
├── config/config.toml
├── kb/                   # Your .md/.html profile docs, templates/, imports/
├── state/                # compiled_kb.json, caches, staging/, local ledgers
└── output/
    ├── pending/          # Tailored bundles awaiting review or manual handoff
    ├── applied/          # Submitted applications + submission-receipt.png
    ├── archive/          # Archived bundles
    └── reports/          # run-<timestamp>.md and .json reports
```

### 4. Configure secrets via environment variables

`config.toml` only stores **env var names** (never raw keys or DSNs). Common optional variables:

| Variable | Purpose |
| --- | --- |
| `JOBMATE_DATABASE_URL` | PostgreSQL connection string |
| `JOBMATE_SERVER_TOKEN` | Bearer token for `jobmate serve` (mandatory for non-loopback binds) |
| `JOBMATE_ALLOWED_ORIGINS` | Comma-separated extra CORS/Origin allowlist entries for `jobmate serve` |
| `OPENROUTER_API_KEY` | OpenRouter cloud provider (free & paid models) |
| `GROQ_API_KEY` | Groq API |
| `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ACCOUNT_ID` | Cloudflare Workers AI |
| `GEMINI_API_KEY` | Google Gemini API (note: free tier trains by default; blocked unless `privacy.allow_training_providers = true`) |
| `GITHUB_TOKEN`, `GITLAB_TOKEN` | Higher GitHub/GitLab API limits for portfolio mining (and GitHub Models) |
| `JOBMATE_GITHUB_API_BASE`, `JOBMATE_GITLAB_API_BASE` | Optional self-hosted or test API base URLs for portfolio mining |
| `NVIDIA_API_KEY`, `OPENAI_API_KEY`, `OPENCODE_API_KEY`, `OPENCODE_MODE`, `OPENCODE_SERVER_PASSWORD` | Additional AI providers and OpenCode mode (`zen_http`, `serve`, `run_cli`) / serve auth |
| `SERPER_API_KEY`, `BRAVE_API_KEY`, `TAVILY_API_KEY` | Optional search APIs (SearXNG URL is set in `config.toml`; HN Algolia and Jina work without keys) |
| `JOBMATE_ALLOW_EXEC_PLUGINS=1` | Explicit opt-in for external `exec_jsonl` source plugins |

Local APIs (`strata` at `http://127.0.0.1:8080/v1`, `ollama` at `http://127.0.0.1:11434/v1`) can be toggled under `[ai.providers.*]` in `config/config.toml`.

---

## Run Guides

### Knowledge Base, Facts & Portfolio

```bash
# Compile KB incrementally (alias: jobmate kb sync)
./bin/jobmate collect

# Check completeness
./bin/jobmate kb lint

# Import LinkedIn export CSVs or JSON Resume placed in kb/imports/
./bin/jobmate kb import

# Upload a zipped KB folder (hardened against zip-slip & symlinks)
./bin/jobmate kb upload ./my-kb.zip

# Stage individual files, inspect/remove, then commit + collect
./bin/jobmate kb stage ./notes.md
./bin/jobmate kb staged
./bin/jobmate kb unstage notes.md
./bin/jobmate kb commit

# Reset compiled cache (add --wipe-kb --yes to clear kb/ and synced DB rows)
./bin/jobmate kb reset

# Add a free-form fact, preference, reusable answer, project, or problem
./bin/jobmate add-fact "I prefer fully remote backend Go roles."

# Mine linked GitHub/GitLab repos and fix commits
./bin/jobmate projects mine
./bin/jobmate problems mine
./bin/jobmate projects list
./bin/jobmate problems list

# Answer queued questions from unattended runs
./bin/jobmate answer
```

### AI Providers & Benchmarks

```bash
./bin/jobmate providers list
./bin/jobmate providers test
./bin/jobmate providers bench --json
```

### Discovery, Evaluation & Explanations

```bash
# Manage sources, pull checksum-verified data packs, refresh web sources
./bin/jobmate sources list
./bin/jobmate sources add https://example.com/jobs.xml --adapter rss_atom
./bin/jobmate sources test <id-or-url>
./bin/jobmate sources pull-packs --url https://example.com/pack.json
./bin/jobmate sources discover-web --force

# Harvest jobs (zero-token adapters + snowballing + SimHash dedup)
./bin/jobmate discover

# Score, check scams/agencies, triage eligibility
./bin/jobmate evaluate
./bin/jobmate digest
./bin/jobmate why <job-id-or-url>
```

### Single-Job Tailoring, Research & Form Inspection

```bash
# Research company intel brief (cached with per-fact TTLs)
./bin/jobmate research "Acme Corp"

# Inspect application form, gates, and country dropdown canary
./bin/jobmate form https://boards.greenhouse.io/company/jobs/123456 --canary-only

# Build full tailored bundle (resume, cover letter, answers, QA, ATS scorecard)
./bin/jobmate job https://boards.greenhouse.io/company/jobs/123456
# Skip outbound HTTP link checks, remote OSINT research, and non-loopback form captures:
./bin/jobmate job <url> --offline-links --deterministic

# Audit an existing bundle including line-by-line data-kb-ref provenance
./bin/jobmate audit <slug>
./bin/jobmate audit <slug> --offline-links
```

### Batch Runs, Approvals, Reports & Offline Prep

```bash
# Non-blocking batch run (defaults to apply_mode from config.toml: prepare_only)
./bin/jobmate run
./bin/jobmate run --unattended --apply-mode prepare_only
./bin/jobmate run --urls https://boards.greenhouse.io/company/jobs/123456

# Review/approve confirm_each bundles
./bin/jobmate approve <slug>
./bin/jobmate approve <slug> --decline

# Manual lifecycle transitions
./bin/jobmate mark <slug> applied
./bin/jobmate archive <slug>

# View latest run report
./bin/jobmate report --last

# Generate offline interactive practice tutorial (zero external requests)
./bin/jobmate prep <slug>
```

### Web UI & Single-Owner Server

Start the embedded 4-view UI locally on loopback (`127.0.0.1:7420`):

```bash
./bin/jobmate serve
# Or open your browser automatically:
./bin/jobmate ui
```

For non-loopback binds (LAN, VPN, or reverse proxy), **a non-empty `JOBMATE_SERVER_TOKEN` is mandatory**—JobMate refuses to start without it and enforces Bearer authentication plus `Origin`/`Sec-Fetch-Site` CSRF checks on all mutating requests:

```bash
export JOBMATE_SERVER_TOKEN="$(openssl rand -hex 32)"
./bin/jobmate serve --host 0.0.0.0 --port 7420
```

Useful flags for `serve` / `ui`:
- `--host` (default `127.0.0.1`; empty host is rejected)
- `--port` (default `7420`)
- `--open` (launch default browser; always enabled for `ui`)
- `--allow-full-auto` (explicitly opt in to `full_auto` run requests via HTTP; rejected with `403` by default)

### Multi-User Scoping & JSON Mode

Global flags work on every command:

```bash
./bin/jobmate --user alice --json status
./bin/jobmate --workspaces-root /path/to/workspaces --user bob collect
```

The HTTP API accepts `?user=<slug>` or the `X-JobMate-User: <slug>` header (including on `/api/v1/events` SSE streams so events stay isolated per user). Deliverable HTML previews are served with sandboxed Content Security Policy headers (`sandbox allow-scripts` without `allow-same-origin` for `prep-app/index.html`, and strict `sandbox` with scripts disabled for `resume.html` / `cover-letter.html`), while unauthenticated loopback binds enforce a loopback `Host` header check against DNS rebinding.

### Database Backup & Restore

```bash
# Streaming Zstandard JSONL archive (default)
./bin/jobmate db export --out backup.tar.zst
./bin/jobmate db import --in backup.tar.zst --mode merge

# Readable JSON format and replace mode
./bin/jobmate db export --format json --out backup.json
./bin/jobmate db import --in backup.json --format json --mode replace
```

---

## Development & Verification

Run the full verification suite (`gofmt`, `go vet`, `golangci-lint`, `nilaway`, `go test -race -shuffle=on`, and static `CGO_ENABLED=0` build):

```bash
./scripts/check.sh
```

Individual Makefile targets:

```bash
make build
make vet
make lint
make nilaway
make test
make clean
```

PostgreSQL integration tests run automatically when `JOBMATE_TEST_DATABASE_URL` (store/backup tests) and `JOBMATE_TEST_PG_URL` (API server test) point at a test database (skipped otherwise):

```bash
JOBMATE_TEST_DATABASE_URL="postgres://jobmate:jobmate@127.0.0.1:5432/jobmate_test?sslmode=disable" \
JOBMATE_TEST_PG_URL="postgres://jobmate:jobmate@127.0.0.1:5432/jobmate_test?sslmode=disable" \
make test
```
