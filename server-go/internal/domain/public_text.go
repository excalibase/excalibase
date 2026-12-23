package domain

// The sentences a customer reads when the platform cannot do something and the
// reason is the platform's own business (EXC-1066, EXC-1070). They carry no
// number, node, store, bucket or plan figure: the detail is in the server log.
// They never tell the customer to pick a smaller size, because that would say
// how full the platform is.
const (
	// MsgNoRoom answers a refusal for lack of the platform's room, for a create or a resize.
	MsgNoRoom = "We can't create this right now. Please try again in a few minutes or contact support."
	// MsgNoRoomForDatabase is why an accepted database failed for lack of room (EXC-1198).
	MsgNoRoomForDatabase = "There is no room for this database right now. Delete it and try again later, or contact support."
	// MsgNoRoomYet answers a start or a deploy the platform has no room to run now.
	MsgNoRoomYet = "We can't start this right now. Please try again in a few minutes or contact support."
	// MsgTryAgain answers a failure the customer cannot act on.
	MsgTryAgain = "We could not do this right now. Please try again, or contact support."
)
