package domain

// MsgNoNetworkPolicies is what a customer reads of a deploy on a cluster that cannot fence the app.
const MsgNoNetworkPolicies = "Your app did not start: the platform cannot fence its network, so it was not started. " +
	"Nothing needs changing in the app; contact the platform's operator."
