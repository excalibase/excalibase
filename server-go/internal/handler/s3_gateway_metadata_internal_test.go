package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// HEAD and GET learn the object's user-defined metadata from the control plane (EXC-1106).
func TestS3GatewayObject_ReturnsTheObjectsUserMetadata(t *testing.T) {
	for _, withURL := range []bool{false, true} {
		rig := newGatewayRig()
		rig.storage.object = &storagesvc.Object{Key: "a.txt", MimeType: "text/plain", UserMetadata: map[string]string{"color": "blue"}}
		op := wire.OpHeadObject
		if withURL {
			op = wire.OpGetObject
		}
		status, raw := rig.call(wire.Object, wire.ObjectRequest{AccessKeyID: "EXS3KEY", Grant: rig.grant(op, "photos", "a.txt"), Bucket: "photos", Key: "a.txt", WithURL: withURL})
		var reply wire.ObjectResponse
		if status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.Metadata["color"] != "blue" {
			t.Fatalf("withURL=%v: %d %s", withURL, status, raw)
		}
	}
}
