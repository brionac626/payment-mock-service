package mockpay

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// HeaderSignature carries the HMAC-SHA256 signature in format "t=<unix>,v1=<hex>".
	HeaderSignature = "X-Payment-Signature"
	// HeaderEventID carries the stable webhook event identifier for idempotency checks.
	HeaderEventID = "X-Payment-Event-Id"
	// HeaderAPIKey carries the merchant API key for server-to-server calls.
	HeaderAPIKey = "X-Merchant-Api-Key"
	// HeaderIdempotencyKey deduplicates session creation requests per merchant.
	HeaderIdempotencyKey = "Idempotency-Key"
)

// SignPayload creates an HMAC-SHA256 signature header in format "t=<unix>,v1=<hex>".
// This is byte-for-byte compatible with the commerce-backend v1 payment-mock contract.
func SignPayload(secret string, ts time.Time, rawBody []byte) string {
	unixStr := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(unixStr))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	sig := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("t=%s,v1=%s", unixStr, sig)
}

// VerifySignature verifies "t=<unix>,v1=<hex>" in constant time and enforces maxSkew replay window.
func VerifySignature(secret, header string, rawBody []byte, now time.Time, maxSkew time.Duration) error {
	if secret == "" {
		return errors.New("webhook secret is empty")
	}
	if header == "" {
		return errors.New("missing signature header")
	}

	var tsStr, sigHex string
	for _, part := range strings.Split(header, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			tsStr = kv[1]
		case "v1":
			sigHex = kv[1]
		}
	}
	if tsStr == "" || sigHex == "" {
		return errors.New("malformed signature header")
	}

	unixTS, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return errors.New("invalid signature timestamp")
	}

	signedAt := time.Unix(unixTS, 0)
	if maxSkew > 0 {
		diff := now.Sub(signedAt)
		if diff < 0 {
			diff = -diff
		}
		if diff > maxSkew {
			return fmt.Errorf("signature timestamp outside allowed skew window (%s)", maxSkew)
		}
	}

	gotSig, err := hex.DecodeString(sigHex)
	if err != nil {
		return errors.New("invalid hex signature")
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tsStr))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	expectedSig := mac.Sum(nil)

	if !hmac.Equal(gotSig, expectedSig) {
		return errors.New("signature mismatch")
	}
	return nil
}
