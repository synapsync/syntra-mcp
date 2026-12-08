// Package enrollmentwire defines the native CLI email enrollment protocol.
package enrollmentwire

import (
	"crypto/sha256"
	"encoding/json"

	v1 "syntra.local/mcp/gen/syntra/v1"
)

const Prefix = "/api/auth/enrollment"
const ProofHeader = "X-Syntra-Enrollment-Proof"

type Intent struct {
	RequestID    string  `json:"requestId"`
	SecretDigest []byte  `json:"secretDigest"`
	Label        string  `json:"label"`
	Capabilities []int32 `json:"capabilities"`
	Lifetime     int32   `json:"lifetimeSeconds"`
}

func (i Intent) Digest() [32]byte {
	data, _ := json.Marshal(i)
	return sha256.Sum256(append([]byte("syntra/native/enrollment-intent/v1\x00"), data...))
}

type OTP struct {
	Intent    Intent `json:"intent"`
	Flow      string `json:"flow"`
	Address   string `json:"address"`
	Challenge string `json:"challenge,omitempty"`
	Code      string `json:"code,omitempty"`
}

type Response struct {
	Challenge  string             `json:"challenge,omitempty"`
	Proof      string             `json:"proof,omitempty"`
	AccountID  string             `json:"accountId,omitempty"`
	Connection *v1.ToolConnection `json:"connection,omitempty"`
}
