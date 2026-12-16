package inventory

import (
	"crypto/sha1" //nolint:gosec // UUIDv5 is defined over SHA-1 (RFC 9562); not used for security
	"fmt"
	"strconv"
)

// uuidNamespace is the fixed UUIDv5 namespace for simulated GPU identities.
// Changing it changes every simulated GPU UUID.
var uuidNamespace = [16]byte{
	0x6f, 0x1c, 0x1b, 0x7e, 0x2d, 0x4a, 0x5b, 0x8e,
	0x9c, 0x3f, 0x0a, 0x1b, 0x2c, 0x3d, 0x4e, 0x5f,
}

// DeviceUUID returns a deterministic, UUID-like identity "GPU-<uuidv5>" for a
// simulated device, derived from "<nodeName>/<idPrefix>/<index>". It is stable
// across restarts and unique across nodes. It is not a real NVIDIA UUID.
func DeviceUUID(nodeName, idPrefix string, index int) string {
	h := sha1.New() //nolint:gosec // see import
	h.Write(uuidNamespace[:])
	h.Write([]byte(nodeName + "/" + idPrefix + "/" + strconv.Itoa(index)))
	var u [16]byte
	copy(u[:], h.Sum(nil))
	u[6] = (u[6] & 0x0f) | 0x50 // version 5
	u[8] = (u[8] & 0x3f) | 0x80 // RFC 9562 variant
	return fmt.Sprintf("GPU-%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}
