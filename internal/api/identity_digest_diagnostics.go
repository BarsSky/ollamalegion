// identity_digest_diagnostics.go — R1231: a short immutable digest of a
// service's baked identity manifest. The archive already carried commit/version
// fields; the digest lets two archives be compared without relying on a single
// field being present in both.

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
)

func identityDigestBytesR1231(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func identityFileDigestR1231(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return identityDigestBytesR1231(data)
}
