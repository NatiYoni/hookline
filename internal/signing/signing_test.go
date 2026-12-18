package signing

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Test vector published with the Standard Webhooks reference libraries.
// vecSecret is public example data, not a real signing secret.
const (
	vecSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	vecID     = "msg_p5jXN8AQM9LWM0D4loKWxJek"
	vecTS     = 1614265330
	vecBody   = `{"test": 2432232314}`
	vecSig    = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
)

func mustSecret(t *testing.T, s string) Secret {
	t.Helper()
	sec, err := ParseSecret(s)
	if err != nil {
		t.Fatal(err)
	}
	return sec
}

func TestSignMatchesSpecVector(t *testing.T) {
	got := mustSecret(t, vecSecret).Sign(vecID, time.Unix(vecTS, 0), []byte(vecBody))
	if got != vecSig {
		t.Fatalf("Sign = %q, want %q", got, vecSig)
	}
}

func TestVerify(t *testing.T) {
	sec := mustSecret(t, vecSecret)
	other, _ := NewSecret()
	otherSec := mustSecret(t, other)
	now := time.Unix(vecTS, 0)

	headers := func(mut func(http.Header)) http.Header {
		h := http.Header{}
		sec.SetHeaders(h, vecID, now, []byte(vecBody))
		if mut != nil {
			mut(h)
		}
		return h
	}

	tests := []struct {
		name    string
		h       http.Header
		body    string
		now     time.Time
		secrets []Secret
		want    error
	}{
		{"valid", headers(nil), vecBody, now, []Secret{sec}, nil},
		{"valid with rotated secret listed second", headers(nil), vecBody, now, []Secret{otherSec, sec}, nil},
		{"valid among several signatures", headers(func(h http.Header) {
			h.Set(HeaderSignature, "v1,bogus "+h.Get(HeaderSignature))
		}), vecBody, now, []Secret{sec}, nil},
		{"tampered body", headers(nil), vecBody + " ", now, []Secret{sec}, ErrNoMatch},
		{"wrong secret", headers(nil), vecBody, now, []Secret{otherSec}, ErrNoMatch},
		{"missing id", headers(func(h http.Header) { h.Del(HeaderID) }), vecBody, now, []Secret{sec}, ErrMissingHeaders},
		{"bad timestamp", headers(func(h http.Header) { h.Set(HeaderTimestamp, "abc") }), vecBody, now, []Secret{sec}, ErrInvalidTimestamp},
		{"too old", headers(nil), vecBody, now.Add(DefaultTolerance + time.Second), []Secret{sec}, ErrTimestampTooOld},
		{"too far in future", headers(nil), vecBody, now.Add(-DefaultTolerance - time.Second), []Secret{sec}, ErrTimestampTooOld},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Verify(tt.h, []byte(tt.body), tt.now, DefaultTolerance, tt.secrets...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Verify = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestNewSecretRoundTrips(t *testing.T) {
	s, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, "whsec_") {
		t.Fatalf("secret %q lacks whsec_ prefix", s)
	}
	if len(mustSecret(t, s)) != 32 {
		t.Fatal("decoded secret is not 32 bytes")
	}
}

func TestParseSecretRejectsBadInput(t *testing.T) {
	for _, in := range []string{"whsec_***", "whsec_c2hvcnQ="} {
		if _, err := ParseSecret(in); err == nil {
			t.Errorf("ParseSecret(%q) succeeded, want error", in)
		}
	}
}
