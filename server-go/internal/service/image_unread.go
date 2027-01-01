package service

import (
	"errors"

	"github.com/excalibase/provisioning-poc/internal/imagedigest"
)

// imageUnreadError is a deploy stopped because the image could not be read from its registry
// (EXC-1386). The log keeps its text; the customer reads sentence, which names nothing inner.
// own is set for an image on the platform's registry, which the customer holds no login for.
type imageUnreadError struct {
	err error
	own bool
}

func (e *imageUnreadError) Error() string { return e.err.Error() }

func (e *imageUnreadError) Unwrap() error { return e.err }

var imageUnreadCauses = []struct {
	cause error
	why   string
}{
	{imagedigest.ErrUnavailable, "the image registry did not answer. Try the deploy again in a few minutes."},
	{imagedigest.ErrNoSuchRegistry, "its image's registry does not exist. Check the name of the image and deploy again."},
	{imagedigest.ErrDenied, "the registry refused access to its image. If the registry is private, save its credential again."},
	{imagedigest.ErrNotFound, "its image is no longer in its registry. Build or push it again."},
	{imagedigest.ErrRateLimited, "the image registry is limiting requests. Try the deploy again later."},
	{imagedigest.ErrNotPublic, "its image's registry is not a public address."},
	{imagedigest.ErrUnusable, "its image cannot be used: it needs 1 to 16 Linux versions, each described by a readable file of at most 4 MB. Change the image and deploy again."},
}

const (
	ownImageRefused   = "the platform's registry refused access to its image. Try the deploy again, or contact support."
	ownImageNotPulled = "Your app did not start: its image could not be pulled. Try the deploy again, or contact support."
)

func (e *imageUnreadError) sentence() string { return "Your app did not start: " + e.why() }

func (e *imageUnreadError) why() string {
	if e.own && errors.Is(e.err, imagedigest.ErrDenied) {
		return ownImageRefused
	}
	for _, known := range imageUnreadCauses {
		if errors.Is(e.err, known.cause) {
			return known.why
		}
	}
	return "its image could not be read from the registry. Try the deploy again."
}
