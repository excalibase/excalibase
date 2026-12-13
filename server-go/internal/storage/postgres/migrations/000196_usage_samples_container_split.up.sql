-- old-binary-safe: new columns with a default; the previous release never reads or writes them
-- What containers (apps, functions) and databases each reserve in a usage sample (EXC-998). The credit meter
-- prices them at different rates. A sample with both at 0 (taken before these columns, or by an older
-- binary) is split from its breakdown when it is read.
ALTER TABLE usage_samples
    ADD COLUMN IF NOT EXISTS container_cpu_milli    BIGINT NOT NULL DEFAULT 0 CHECK (container_cpu_milli >= 0),
    ADD COLUMN IF NOT EXISTS container_memory_bytes BIGINT NOT NULL DEFAULT 0 CHECK (container_memory_bytes >= 0),
    ADD COLUMN IF NOT EXISTS container_disk_bytes   BIGINT NOT NULL DEFAULT 0 CHECK (container_disk_bytes >= 0),
    ADD COLUMN IF NOT EXISTS database_cpu_milli     BIGINT NOT NULL DEFAULT 0 CHECK (database_cpu_milli >= 0),
    ADD COLUMN IF NOT EXISTS database_memory_bytes  BIGINT NOT NULL DEFAULT 0 CHECK (database_memory_bytes >= 0),
    ADD COLUMN IF NOT EXISTS database_disk_bytes    BIGINT NOT NULL DEFAULT 0 CHECK (database_disk_bytes >= 0);
