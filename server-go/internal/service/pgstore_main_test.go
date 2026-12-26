//go:build integration || live

package service

import "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"

func init() { atExit = append(atExit, pgstore.Shutdown) }
