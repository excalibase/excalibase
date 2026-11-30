// Package egresscap holds a project to its plan's monthly outbound allowance (EXC-844).
// Once the metered egress of a project passes the allowance, the project is
// recorded as capped for the calendar month (UTC), its apps are throttled by the
// free-limits sweeper, its owner is mailed and the admin review list gets a row.
// The meter's numbers are the only input; nothing here looks at traffic content.
package egresscap
