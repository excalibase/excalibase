package apidiff

// SQL words the parsers match more than once.
const (
	kwExists        = "exists"
	kwAutoIncrement = "auto_increment"
	kwConstraint    = "constraint"
	kwCascade       = "cascade"
	kwCheck         = "check"
	kwColumn        = "column"
	kwDefault       = "default"
	kwIndex         = "index"
	kwTable         = "table"
	kwPrimary       = "primary"

	// defaultSchema is the Postgres schema a bare name falls into.
	defaultSchema = "public"
)
