CREATE TABLE IF NOT EXISTS sources (
    id                  TEXT NOT NULL,
    user_id             BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    origin              TEXT NOT NULL,
    discovered_via      TEXT NOT NULL DEFAULT '',
    adapter             TEXT NOT NULL,
    endpoint_url        TEXT NOT NULL,
    selector_cache      JSONB NOT NULL DEFAULT '{}'::jsonb,
    refresh_interval_s  INTEGER NOT NULL DEFAULT 43200,
    etag                TEXT NOT NULL DEFAULT '',
    last_modified       TEXT NOT NULL DEFAULT '',
    last_polled_at      TIMESTAMPTZ,
    health_score        DOUBLE PRECISION NOT NULL DEFAULT 1.0,
    failure_count       INTEGER NOT NULL DEFAULT 0,
    status              TEXT NOT NULL DEFAULT 'active',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE TABLE IF NOT EXISTS jobs (
    canonical_id         TEXT NOT NULL,
    user_id              BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    simhash_64           BIGINT NOT NULL DEFAULT 0,
    -- Unsigned 16-bit LSH bands stored in INTEGER to avoid SMALLINT sign-bit wrapping.
    band0                INTEGER NOT NULL DEFAULT 0 CHECK (band0 BETWEEN 0 AND 65535),
    band1                INTEGER NOT NULL DEFAULT 0 CHECK (band1 BETWEEN 0 AND 65535),
    band2                INTEGER NOT NULL DEFAULT 0 CHECK (band2 BETWEEN 0 AND 65535),
    band3                INTEGER NOT NULL DEFAULT 0 CHECK (band3 BETWEEN 0 AND 65535),
    source_refs          JSONB NOT NULL DEFAULT '[]'::jsonb,
    title                TEXT NOT NULL,
    normalized_title     TEXT NOT NULL,
    company              TEXT NOT NULL,
    company_slug         TEXT NOT NULL,
    company_domain       TEXT NOT NULL DEFAULT '',
    apply_url            TEXT NOT NULL,
    ats_type             TEXT NOT NULL DEFAULT '',
    location_raw         TEXT NOT NULL DEFAULT '',
    work_mode            TEXT NOT NULL DEFAULT '',
    timezone_bounds      TEXT NOT NULL DEFAULT '',
    compensation_parsed  JSONB,
    required_skills      JSONB NOT NULL DEFAULT '[]'::jsonb,
    optional_skills      JSONB NOT NULL DEFAULT '[]'::jsonb,
    raw_description      TEXT NOT NULL DEFAULT '',
    description_sections JSONB NOT NULL DEFAULT '{}'::jsonb,
    posted_at            TIMESTAMPTZ,
    first_seen_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    repost_count         INTEGER NOT NULL DEFAULT 0,
    assessment_signals   JSONB NOT NULL DEFAULT '[]'::jsonb,
    PRIMARY KEY (user_id, canonical_id)
);

CREATE INDEX IF NOT EXISTS idx_jobs_user_band0 ON jobs (user_id, band0);
CREATE INDEX IF NOT EXISTS idx_jobs_user_band1 ON jobs (user_id, band1);
CREATE INDEX IF NOT EXISTS idx_jobs_user_band2 ON jobs (user_id, band2);
CREATE INDEX IF NOT EXISTS idx_jobs_user_band3 ON jobs (user_id, band3);
CREATE INDEX IF NOT EXISTS idx_jobs_user_company ON jobs (user_id, company_slug);

CREATE TABLE IF NOT EXISTS evaluations (
    job_id                TEXT NOT NULL,
    user_id               BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    track                 TEXT NOT NULL,
    hard_filter_passed    BOOLEAN NOT NULL DEFAULT false,
    disqualifiers         JSONB NOT NULL DEFAULT '[]'::jsonb,
    eligibility_status    TEXT NOT NULL,
    eligibility_notes     JSONB NOT NULL DEFAULT '[]'::jsonb,
    score_total           DOUBLE PRECISION NOT NULL DEFAULT 0,
    score_breakdown       JSONB NOT NULL DEFAULT '{}'::jsonb,
    risk_flags            JSONB NOT NULL DEFAULT '[]'::jsonb,
    scam_flags            JSONB NOT NULL DEFAULT '[]'::jsonb,
    agency_flag           BOOLEAN NOT NULL DEFAULT false,
    sponsor_registry_hits JSONB NOT NULL DEFAULT '[]'::jsonb,
    evaluated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    selection_run_id      TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (user_id, job_id)
);

CREATE INDEX IF NOT EXISTS idx_evaluations_user_score ON evaluations (user_id, score_total DESC);

CREATE TABLE IF NOT EXISTS companies (
    company_slug TEXT NOT NULL,
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    brief        JSONB NOT NULL DEFAULT '{}'::jsonb,
    researched_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ttl_expires_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, company_slug)
);

CREATE TABLE IF NOT EXISTS applications (
    slug             TEXT NOT NULL,
    user_id          BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    job_id           TEXT NOT NULL,
    state            TEXT NOT NULL,
    channel          TEXT NOT NULL DEFAULT 'manual',
    resume_variant   TEXT NOT NULL DEFAULT '',
    bullet_ids       JSONB NOT NULL DEFAULT '[]'::jsonb,
    discovered_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    ready_at         TIMESTAMPTZ,
    submitted_at     TIMESTAMPTZ,
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    blocker          TEXT NOT NULL DEFAULT '',
    outcome          TEXT NOT NULL DEFAULT 'pending',
    next_followup_at TIMESTAMPTZ,
    PRIMARY KEY (user_id, slug)
);

CREATE INDEX IF NOT EXISTS idx_applications_user_state ON applications (user_id, state);

CREATE TABLE IF NOT EXISTS proud_projects (
    id                      TEXT NOT NULL,
    user_id                 BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title                   TEXT NOT NULL,
    repo_url                TEXT NOT NULL DEFAULT '',
    live_url                TEXT NOT NULL DEFAULT '',
    summary                 TEXT NOT NULL,
    stack                   JSONB NOT NULL DEFAULT '[]'::jsonb,
    architecture_highlights JSONB NOT NULL DEFAULT '[]'::jsonb,
    impact_metrics          JSONB NOT NULL DEFAULT '[]'::jsonb,
    status                  TEXT NOT NULL DEFAULT 'confirmed',
    source_etag             TEXT NOT NULL DEFAULT '',
    provenance              JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE TABLE IF NOT EXISTS solved_problems (
    id                     TEXT NOT NULL,
    user_id                BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title                  TEXT NOT NULL,
    project_ref            TEXT NOT NULL DEFAULT '',
    commit_sha             TEXT NOT NULL DEFAULT '',
    commit_url             TEXT NOT NULL DEFAULT '',
    symptom                TEXT NOT NULL,
    root_cause             TEXT NOT NULL,
    solution_and_tradeoffs TEXT NOT NULL,
    impact                 TEXT NOT NULL DEFAULT '',
    tags                   JSONB NOT NULL DEFAULT '[]'::jsonb,
    status                 TEXT NOT NULL DEFAULT 'confirmed',
    provenance             JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE TABLE IF NOT EXISTS memory_entries (
    id         TEXT NOT NULL,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    title      TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL,
    tags       JSONB NOT NULL DEFAULT '[]'::jsonb,
    source_ref TEXT NOT NULL DEFAULT '',
    confidence DOUBLE PRECISION NOT NULL DEFAULT 1.0,
    search_vec tsvector GENERATED ALWAYS AS (
        to_tsvector('english', coalesce(title, '') || ' ' || coalesce(body, ''))
    ) STORED,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE INDEX IF NOT EXISTS idx_memory_entries_search_vec
    ON memory_entries USING GIN (search_vec);
CREATE INDEX IF NOT EXISTS idx_memory_entries_user_kind
    ON memory_entries (user_id, kind);

CREATE TABLE IF NOT EXISTS learned_ai_tells (
    id           TEXT NOT NULL,
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    pattern      TEXT NOT NULL,
    kind         TEXT NOT NULL DEFAULT 'phrase',
    source_model TEXT NOT NULL DEFAULT '',
    hit_count    INTEGER NOT NULL DEFAULT 1,
    active       BOOLEAN NOT NULL DEFAULT true,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE TABLE IF NOT EXISTS humanizer_events (
    id          TEXT NOT NULL,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    doc_kind    TEXT NOT NULL,
    model       TEXT NOT NULL DEFAULT '',
    before_text TEXT NOT NULL,
    after_text  TEXT NOT NULL,
    rules_hit   JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE TABLE IF NOT EXISTS prompt_cache (
    prompt_hash TEXT NOT NULL,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider    TEXT NOT NULL,
    model       TEXT NOT NULL,
    response    TEXT NOT NULL,
    tokens_in   INTEGER NOT NULL DEFAULT 0,
    tokens_out  INTEGER NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ,
    PRIMARY KEY (user_id, prompt_hash)
);

CREATE TABLE IF NOT EXISTS ai_calls (
    id          TEXT NOT NULL,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    run_id      TEXT NOT NULL DEFAULT '',
    prompt_hash TEXT NOT NULL,
    tier        TEXT NOT NULL,
    provider    TEXT NOT NULL,
    model       TEXT NOT NULL,
    tokens_in   INTEGER NOT NULL DEFAULT 0,
    tokens_out  INTEGER NOT NULL DEFAULT 0,
    latency_ms  INTEGER NOT NULL DEFAULT 0,
    outcome     TEXT NOT NULL,
    error_kind  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

CREATE INDEX IF NOT EXISTS idx_ai_calls_user_created ON ai_calls (user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS quota_ledger (
    provider        TEXT NOT NULL,
    model           TEXT NOT NULL,
    user_id         BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rpd_used_today  INTEGER NOT NULL DEFAULT 0,
    rpd_limit       INTEGER NOT NULL DEFAULT 0,
    tokens_used_day BIGINT NOT NULL DEFAULT 0,
    rpm_remaining   INTEGER,
    cooldown_until  TIMESTAMPTZ,
    disabled_reason TEXT NOT NULL DEFAULT '',
    reset_at        TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, provider, model)
);

CREATE TABLE IF NOT EXISTS pending_questions (
    id            TEXT NOT NULL,
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    question_key  TEXT NOT NULL DEFAULT '',
    question      TEXT NOT NULL,
    context       TEXT NOT NULL DEFAULT '',
    job_id        TEXT NOT NULL DEFAULT '',
    options       JSONB NOT NULL DEFAULT '[]'::jsonb,
    answer        TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'pending',
    persist_to_kb BOOLEAN NOT NULL DEFAULT true,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    answered_at   TIMESTAMPTZ,
    PRIMARY KEY (user_id, id)
);

CREATE INDEX IF NOT EXISTS idx_pending_questions_user_status ON pending_questions (user_id, status);

CREATE TABLE IF NOT EXISTS form_templates (
    vendor_key    TEXT NOT NULL,
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    template_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, vendor_key)
);

CREATE TABLE IF NOT EXISTS registry_packs (
    pack_id    TEXT NOT NULL,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    version    TEXT NOT NULL,
    checksum   TEXT NOT NULL,
    source_url TEXT NOT NULL DEFAULT '',
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, pack_id)
);
