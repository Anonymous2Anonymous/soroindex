-- 0010_matched_version: store, next to each verdict, the newest version of
-- the SEP whose own interface the Wasm implements (match.Versions.Highest,
-- the value the API reports as matched_version), so /v1/contracts can
-- filter on it with the primary key (#276). NULL when no version is
-- implemented, for no_spec, when the functions are unknown, and on rows
-- written before this migration until `sync --recompute` fills them.

ALTER TABLE interface_matches ADD COLUMN matched_version TEXT;
