CREATE INDEX IF NOT EXISTS idx_jobs_user_apply_url
    ON jobs (user_id, apply_url);
CREATE INDEX IF NOT EXISTS idx_jobs_user_last_seen
    ON jobs (user_id, last_seen_at DESC, canonical_id ASC);
CREATE INDEX IF NOT EXISTS idx_applications_user_updated
    ON applications (user_id, updated_at DESC, slug ASC);
CREATE INDEX IF NOT EXISTS idx_applications_user_job
    ON applications (user_id, job_id);
CREATE INDEX IF NOT EXISTS idx_learned_ai_tells_user_active
    ON learned_ai_tells (user_id, active);
CREATE INDEX IF NOT EXISTS idx_prompt_cache_user_expires
    ON prompt_cache (user_id, expires_at);

ALTER TABLE ai_calls
    ADD COLUMN IF NOT EXISTS is_local BOOLEAN;

UPDATE ai_calls
SET is_local = (
    lower(provider) IN ('strata', 'ollama')
    OR lower(provider) LIKE 'llama%'
    OR lower(provider) LIKE 'lmstudio%'
    OR lower(provider) LIKE 'lm_studio%'
    OR lower(provider) LIKE 'vllm%'
    OR lower(provider) LIKE 'local%'
)
WHERE is_local IS NULL;

ALTER TABLE ai_calls
    ALTER COLUMN is_local SET DEFAULT false,
    ALTER COLUMN is_local SET NOT NULL;
