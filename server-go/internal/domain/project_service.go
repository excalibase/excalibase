package domain

// Service kinds a project container lists.
const (
	ServiceDatabase = "database"
	ServiceApp      = "app"
	ServiceSite     = "site"
)

// ProjectService is one service of a project container, as a list shows it.
type ProjectService struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	// NoDatabase marks the database entry of a project that has none.
	NoDatabase bool `json:"noDatabase,omitempty"`
	// DatabaseState is set on a running database whose copies are all gone or cannot be read (EXC-1202).
	DatabaseState string `json:"databaseState,omitempty"`
}

// What a database meant to run is, when the cluster does not show it running (EXC-1202).
const (
	DatabaseDown    = "DOWN"
	DatabaseUnknown = "UNKNOWN"
)

// StuckService is an app or a site that still hangs on a container marked DELETED, with
// the project id its row is keyed by.
type StuckService struct {
	Kind      string
	ProjectID string
	ID        string
}
