-- 0003_request_log_route: label each request row with the surface that
-- produced it ("POST /api/cli/chat" or "playground"). A bounded enum, not a
-- raw path; the empty default keeps pre-existing rows valid.
ALTER TABLE request_log ADD COLUMN route TEXT NOT NULL DEFAULT '';
