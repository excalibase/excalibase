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
}
