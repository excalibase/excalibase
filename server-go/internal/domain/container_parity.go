package domain

// ContainerParity is what the scheduled container parity check found (EXC-764
// R1): counts of rows where the old binary's writes and the projects table
// disagree. Anything above zero is an alert.
type ContainerParity struct {
	// UnresolvedErrors counts container_sync_errors rows nobody has resolved.
	UnresolvedErrors int
	// MissingContainerID counts database rows with no container.
	MissingContainerID int
	// DanglingContainerID counts database rows whose container does not exist.
	DanglingContainerID int
	// Drift counts databases alone in their container whose copied columns differ from it.
	Drift int
	// ContainerTableGaps counts rows of the container-level tables, of a project that has a container, left without one.
	ContainerTableGaps int
}

// Clean reports whether nothing needs attention.
func (p ContainerParity) Clean() bool {
	return p.UnresolvedErrors == 0 && p.MissingContainerID == 0 && p.DanglingContainerID == 0 && p.Drift == 0 && p.ContainerTableGaps == 0
}
