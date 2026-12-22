//go:build integration

package schema

// The image tests in package schema_test start the same containers.
var (
	StartImageForMajor = startImageForMajor
	MajorsUnderTest    = majorsUnderTest
	RequireImageTests  = requireImageTests
)
