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
}

// StuckService is an app or a site that still hangs on a container marked DELETED, with
// the project id its row is keyed by.
type StuckService struct {
	Kind      string
	ProjectID string
	ID        string
}
