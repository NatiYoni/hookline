// Package signing signs and verifies webhook payloads following the
// Standard Webhooks specification (https://www.standardwebhooks.com/).
//
// The signed content is "{msg_id}.{timestamp}.{body}", signed with
// HMAC-SHA256 and sent as "v1,<base64 signature>" in the webhook-signature
// header. Several space-separated signatures may be sent so receivers keep
// working while a secret is rotated.
package signing

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Header names defined by the Standard Webhooks spec.
const (
	HeaderID        = "webhook-id"
	HeaderTimestamp = "webhook-timestamp"
	HeaderSignature = "webhook-signature"

	secretPrefix = "whsec_"
	// DefaultTolerance is how far a timestamp may drift before Verify
	// rejects it, which bounds replay attacks.
	DefaultTolerance = 5 * time.Minute
)

// Errors returned by Verify.
var (
	ErrMissingHeaders   = errors.New("signing: missing webhook headers")
	ErrInvalidTimestamp = errors.New("signing: invalid timestamp")
	ErrTimestampTooOld  = errors.New("signing: timestamp outside tolerance")
	ErrNoMatch          = errors.New("signing: no matching signature")
)

// Secret is a decoded signing key.
type Secret []byte

// NewSecret returns a random 32-byte secret in its "whsec_" text form.
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("signing: generate secret: %w", err)
	}
	return secretPrefix + base64.StdEncoding.EncodeToString(b), nil
}

// ParseSecret decodes a "whsec_<base64>" secret. The prefix is optional.
func ParseSecret(s string) (Secret, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, secretPrefix))
	if err != nil {
		return nil, fmt.Errorf("signing: secret is not base64: %w", err)
	}
	if len(raw) < 16 {
		return nil, errors.New("signing: secret must be at least 16 bytes")
	}
	return raw, nil
}

// Sign returns the "v1,<base64>" signature for one message.
func (s Secret) Sign(msgID string, ts time.Time, body []byte) string {
	mac := hmac.New(sha256.New, s)
	mac.Write([]byte(msgID))
	mac.Write([]byte{'.'})
	mac.Write([]byte(strconv.FormatInt(ts.Unix(), 10)))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// SetHeaders writes the three Standard Webhooks headers onto h.
func (s Secret) SetHeaders(h http.Header, msgID string, ts time.Time, body []byte) {
	h.Set(HeaderID, msgID)
	h.Set(HeaderTimestamp, strconv.FormatInt(ts.Unix(), 10))
	h.Set(HeaderSignature, s.Sign(msgID, ts, body))
}

// Verify checks the headers of a received webhook against any of the given
// secrets, rejecting timestamps further than tolerance from now.
func Verify(h http.Header, body []byte, now time.Time, tolerance time.Duration, secrets ...Secret) error {
	id, tsRaw, sigs := h.Get(HeaderID), h.Get(HeaderTimestamp), h.Get(HeaderSignature)
	if id == "" || tsRaw == "" || sigs == "" {
		return ErrMissingHeaders
	}
	unix, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil {
		return ErrInvalidTimestamp
	}
	ts := time.Unix(unix, 0)
	if d := now.Sub(ts); d > tolerance || d < -tolerance {
		return ErrTimestampTooOld
	}
	for _, secret := range secrets {
		want := secret.Sign(id, ts, body)
		for _, got := range strings.Fields(sigs) {
			if hmac.Equal([]byte(got), []byte(want)) {
				return nil
			}
		}
	}
	return ErrNoMatch
}
