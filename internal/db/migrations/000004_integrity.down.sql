DROP INDEX IF EXISTS idx_deliverables_project_sprint;
DROP INDEX IF EXISTS idx_events_project_created;
DROP INDEX IF EXISTS idx_password_resets_user;
DROP INDEX IF EXISTS idx_refresh_tokens_user;
DROP INDEX IF EXISTS idx_payment_claims_billing;
DROP INDEX IF EXISTS idx_srs_versions_project_version;
DROP INDEX IF EXISTS idx_resources_r2_key;

DROP TRIGGER IF EXISTS projects_currency_mxn_update;
DROP TRIGGER IF EXISTS projects_currency_mxn_insert;
