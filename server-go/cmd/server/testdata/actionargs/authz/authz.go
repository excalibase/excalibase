package authz

type Action string

const DatabaseCreate Action = "database:Create"

func May(action Action) bool { return action == DatabaseCreate }
