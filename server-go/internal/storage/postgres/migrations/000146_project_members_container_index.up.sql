-- Member reads and the sibling-delete guard look rows up by container (EXC-942).
CREATE INDEX IF NOT EXISTS project_members_container_id_idx ON project_members (container_id);
