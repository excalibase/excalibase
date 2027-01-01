// A program that is not a test binary, for TestCheapPasswordsAreRefusedOutsideATestBinary.
package main

import "github.com/excalibase/provisioning-poc/internal/auth"

func main() { auth.CheapPasswordsForTests() }
