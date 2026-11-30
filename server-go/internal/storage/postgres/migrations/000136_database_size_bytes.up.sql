-- Exact database size per sample (EXC-898). database_size_gb is a whole-GiB
-- figure, so every database under 1 GiB was recorded as 0.
ALTER TABLE database_metrics ADD COLUMN IF NOT EXISTS database_size_bytes BIGINT;
