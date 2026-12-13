ALTER TABLE usage_samples
    DROP COLUMN IF EXISTS container_cpu_milli,
    DROP COLUMN IF EXISTS container_memory_bytes,
    DROP COLUMN IF EXISTS container_disk_bytes,
    DROP COLUMN IF EXISTS database_cpu_milli,
    DROP COLUMN IF EXISTS database_memory_bytes,
    DROP COLUMN IF EXISTS database_disk_bytes;
