-- parley dispatch reset sets this: a client cursor taken before it gives resync_required (§17 cursor safety).
ALTER TABLE dispatch_config ADD COLUMN reset_at timestamptz;
