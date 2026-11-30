-- 000004_integrity: indexes and constraints that align the SQLite schema with
-- the documented business rules (see specifics.md §8.1 and §9).

-- Single currency: MXN only. A trigger enforces the rule without rebuilding the
-- projects table, which would require disabling foreign keys (impossible inside
-- the migration transaction) and risk the whole schema. It also neutralises the
-- legacy DEFAULT 'USD' left behind by 000001.
CREATE TRIGGER projects_currency_mxn_insert
BEFORE INSERT ON projects
WHEN NEW.currency <> 'MXN'
BEGIN
    SELECT RAISE(ABORT, 'projects.currency must be MXN');
END;

CREATE TRIGGER projects_currency_mxn_update
BEFORE UPDATE OF currency ON projects
WHEN NEW.currency <> 'MXN'
BEGIN
    SELECT RAISE(ABORT, 'projects.currency must be MXN');
END;

-- Every /files/{key} download resolves the resource by r2_key, which was a full
-- table scan. Non-unique on purpose: the key embeds UnixNano and a pre-existing
-- duplicate must not block startup.
CREATE INDEX IF NOT EXISTS idx_resources_r2_key ON resources(r2_key);

-- SRS versions are numbered per project; this covers the history listing and the
-- NextSRSVersion lookup.
CREATE INDEX IF NOT EXISTS idx_srs_versions_project_version ON srs_versions(project_id, version);

-- Foreign lookups that were full table scans.
CREATE INDEX IF NOT EXISTS idx_payment_claims_billing ON payment_claims(billing_id);
CREATE INDEX IF NOT EXISTS idx_refresh_tokens_user ON refresh_tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_password_resets_user ON password_resets(user_id);

-- Ordered reads that fell back to a temporary B-tree.
CREATE INDEX IF NOT EXISTS idx_events_project_created ON project_events(project_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_deliverables_project_sprint ON deliverables(project_id, is_accepted, sprint_num DESC);
