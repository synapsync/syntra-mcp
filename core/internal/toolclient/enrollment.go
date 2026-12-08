package toolclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"syntra.local/mcp/internal/enrollmentwire"
	"syntra.local/mcp/internal/identity"
)

type OTPAttempt struct {
	profile         *Profile
	intent          enrollmentwire.Intent
	flow, challenge string
}

func (c *Client) PrepareOTP(store *Store, config Config) (*OTPAttempt, error) {
	if config.Validate() != nil || config.APIOrigin != c.origin {
		return nil, ErrProfile
	}
	p, err := store.Load()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if p != nil && p.Method == browserLoginMethod {
		return nil, errors.New("browser profile cannot be replaced through OTP login")
	}
	if p != nil && !SameConfig(p.Config, config) {
		return nil, errors.New("existing profile configuration differs; retained without replacement")
	}
	if p == nil {
		p, err = newPending(config, "")
		if err != nil {
			return nil, err
		}
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, errors.New("system randomness unavailable")
	}
	sum := sha256.Sum256([]byte(p.Secret))
	caps := make([]int32, len(p.Config.Capabilities))
	for i, capability := range p.Config.Capabilities {
		caps[i] = int32(capability)
	}
	return &OTPAttempt{profile: p, flow: base64.RawURLEncoding.EncodeToString(random[:]),
		intent: enrollmentwire.Intent{RequestID: p.RequestID, SecretDigest: sum[:], Label: p.Config.Label,
			Capabilities: caps, Lifetime: p.Config.LifetimeSeconds}}, nil
}

func (c *Client) enrollmentRequest(ctx context.Context, path string, body any, proof string, wantStatus int) (enrollmentwire.Response, error) {
	var out enrollmentwire.Response
	raw, err := json.Marshal(body)
	if err != nil {
		return out, errors.New("invalid CLI enrollment request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+enrollmentwire.Prefix+path, bytes.NewReader(raw))
	if err != nil {
		return out, errors.New("invalid CLI enrollment request")
	}
	req.Header.Set("Content-Type", "application/json")
	if proof != "" {
		req.Header.Set(enrollmentwire.ProofHeader, proof)
	}
	res, err := c.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode != wantStatus {
		switch res.StatusCode {
		case http.StatusUnauthorized:
			return out, errors.New("the code or enrollment proof is invalid or expired; start OTP login again")
		case http.StatusForbidden:
			return out, errors.New("this Syntra account cannot enroll tools; complete your profile in the web app")
		case http.StatusConflict:
			return out, errors.New("existing enrollment differs; the local profile was retained")
		case http.StatusNotFound:
			return out, errors.New("native OTP enrollment is unavailable at this API origin; use browser login or update the API and CLI")
		default:
			return out, fmt.Errorf("OTP enrollment failed (HTTP %d)", res.StatusCode)
		}
	}
	d := json.NewDecoder(res.Body)
	if d.Decode(&out) != nil || d.Decode(new(any)) != io.EOF {
		return enrollmentwire.Response{}, errors.New("invalid CLI enrollment response")
	}
	return out, nil
}

func (c *Client) RequestOTP(ctx context.Context, a *OTPAttempt, email string) error {
	address, err := identity.NormalizeEmail(email)
	if err != nil {
		return errors.New("invalid email")
	}
	out, err := c.enrollmentRequest(ctx, "/request", enrollmentwire.OTP{Address: address, Flow: a.flow, Intent: a.intent}, "", http.StatusAccepted)
	if err != nil {
		return err
	}
	if !validUUID(out.Challenge) {
		return errors.New("invalid enrollment challenge")
	}
	a.challenge = out.Challenge
	return nil
}

func (c *Client) VerifyOTP(ctx context.Context, a *OTPAttempt, email string, code []byte) (enrollmentwire.Response, error) {
	address, err := identity.NormalizeEmail(email)
	if err != nil || a.challenge == "" || len(code) != 6 {
		return enrollmentwire.Response{}, errors.New("invalid email OTP")
	}
	for _, digit := range code {
		if digit < '0' || digit > '9' {
			return enrollmentwire.Response{}, errors.New("invalid email OTP")
		}
	}
	return c.enrollmentRequest(ctx, "/verify", enrollmentwire.OTP{Address: address, Flow: a.flow, Intent: a.intent, Challenge: a.challenge, Code: string(code)}, "", http.StatusOK)
}

// CompleteLogin persists the exact pending tool intent before exchanging proof.
// A lost response can be reconciled after another OTP using the same intent.
func (c *Client) CompleteLogin(ctx context.Context, store *Store, a *OTPAttempt, verified enrollmentwire.Response) (*Profile, error) {
	if !validUUID(verified.AccountID) || !opaqueProof(verified.Proof) {
		return nil, errors.New("invalid enrollment proof")
	}
	p := a.profile
	if p.AccountID != "" && p.AccountID != verified.AccountID {
		return nil, errors.New("existing profile belongs to another application account")
	}
	if p.State == "active" {
		if _, err := c.Identity(ctx, p); err != nil {
			return nil, err
		}
		return p, nil
	}
	p.AccountID = verified.AccountID
	p.Config.ProviderOrigin, p.Config.PublishableKey = "", ""
	if err := store.Save(p); err != nil {
		return nil, err
	}
	out, err := c.enrollmentRequest(ctx, "/exchange", a.intent, verified.Proof, http.StatusOK)
	if err != nil {
		return nil, err
	}
	if out.AccountID != p.AccountID {
		return nil, errors.New("connection account differs from the authenticated account")
	}
	if err := validateConnection(p, out.Connection, false); err != nil {
		return nil, err
	}
	p.State = "active"
	p.ConnectionID = out.Connection.Id
	p.CreatedAt = out.Connection.CreatedAt.AsTime().Format(time.RFC3339Nano)
	p.ExpiresAt = out.Connection.ExpiresAt.AsTime().Format(time.RFC3339Nano)
	if err := store.Save(p); err != nil {
		return nil, err
	}
	return p, nil
}

func opaqueProof(value string) bool {
	key, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(value) == 43 && len(key) == 32
}
