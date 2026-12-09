package decision

// Kind is what a request's path names, once looked up.
type Kind int

const (
	// KindUnresolved is the zero value: the id did not resolve, or could not
	// be looked up. It is always a deny.
	KindUnresolved Kind = iota
	// KindNone is a route that names no tenant.
	KindNone
	// KindOrg is an organisation, "org" in a policy.
	KindOrg
	// KindProject is a project container or something inside one.
	KindProject
)

// Resource is the thing a request is about, as the database says. OrgID is the
// org that owns it, read from the project or org row, never from the request.
type Resource struct {
	Kind Kind
	// Unavailable is set with KindUnresolved when the lookup could not answer,
	// as opposed to answering "no such id".
	Unavailable bool
	OrgID       string
	// ProjectID is the owning project container (prj-), "" for an org.
	ProjectID string
	// PathID is the canonical form of the project id the path carried: the prj-
	// id, or the internal database key a database id resolves to. A token
	// bound to a project is compared with it.
	PathID string
	// DatabaseKey is the internal key of the database the path named, when it named one.
	DatabaseKey string
	// SiteID is the site the path named, when it named one.
	SiteID string
	// Name is the resource as policies write it: "org", "project/{prj}", a
	// database in it, or a service inside the project or that database.
	Name string
}

func (r Resource) resolved() bool {
	return r.Kind != KindUnresolved && (r.Kind == KindNone || (r.OrgID != "" && r.Name != ""))
}
