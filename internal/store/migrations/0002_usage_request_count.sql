-- 0002_usage_request_count: the P3-10 rollup carries the request count per
-- (day, model) so the usage page can show volume, not only tokens. The default
-- keeps pre-existing rollup rows valid; the next retention sweep only adds
-- counts for events it rolls up.
ALTER TABLE usage_daily ADD COLUMN request_count INTEGER NOT NULL DEFAULT 0;
