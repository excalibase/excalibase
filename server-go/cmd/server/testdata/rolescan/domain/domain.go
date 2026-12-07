package domain

const (
	OrgRoleOwner = "owner"
	OrgRoleAdmin = "admin"
)

type OrgRole string

type OrgMember struct{ Role string }

type Org struct{ Role string }

type Typed struct{ Role OrgRole }

type ProjectMember struct{ Role string }
