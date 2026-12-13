-- old-binary-safe: new columns with a default; the previous release never reads or writes them
-- The part of each usage sample that containers (apps, functions) reserve (EXC-998). The credit meter
-- prices containers and databases at different rates; the rest of the totals is databases. Samples
-- taken before this column existed read as all databases.
ALTER TABLE usage_samples
    ADD COLUMN IF NOT EXISTS container_cpu_milli    BIGINT NOT NULL DEFAULT 0 CHECK (container_cpu_milli >= 0),
    ADD COLUMN IF NOT EXISTS container_memory_bytes BIGINT NOT NULL DEFAULT 0 CHECK (container_memory_bytes >= 0),
    ADD COLUMN IF NOT EXISTS container_disk_bytes   BIGINT NOT NULL DEFAULT 0 CHECK (container_disk_bytes >= 0);
