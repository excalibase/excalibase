package main

import custommw "github.com/excalibase/provisioning-poc/internal/middleware"

// functionBodyRoom is what running function calls may hold in bodies, which are
// kept until a call ends. A call counts with the length it declares. One address
// can run about 60 calls with 1 MiB of body at once; small calls have room of
// their own when larger ones have taken theirs.
var functionBodyRoom = custommw.BodyRoom{
	PerAddress: 64 << 20, InAll: 128 << 20,
	Small: 64 << 10, SmallPerAddress: 8 << 20, SmallInAll: 32 << 20,
	Largest: 1 << 20, PerCall: 32 << 10,
}
