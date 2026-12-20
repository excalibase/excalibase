package service

import "github.com/excalibase/provisioning-poc/internal/domain"

// setPublicPostgresStrings gives the view its public connection strings. A
// project holding no public port has no address to dial: like an installation
// without public ports, it hands out no string rather than one ending ":0"
// (EXC-1055).
func setPublicPostgresStrings(view *DBEndpointView, inst *domain.DatabaseInstance, host string, port int) {
	if port <= 0 {
		return
	}
	set := domain.DBEndpointConnectionStrings(host, port, inst.Username, inst.DatabaseName)
	view.Connection.RequireTLS = set.RequireTLS
	view.Connection.AllowPlaintext = set.AllowPlaintext
}
