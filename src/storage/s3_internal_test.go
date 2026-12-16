package storage

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSignV4EmptyPathFallback(t *testing.T) {
	s := NewS3Disk(S3Config{
		Endpoint:        "http://example.com",
		Region:          "us-east-1",
		Bucket:          "b",
		AccessKeyID:     "AKIA",
		SecretAccessKey: "SECRET",
	})
	req, err := http.NewRequest(http.MethodGet, "http://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.signV4(req, nil, time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC))
	if !strings.HasPrefix(req.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
		t.Fatalf("expected SigV4 header, got %q", req.Header.Get("Authorization"))
	}
}

func TestPresignedURLDeterministicSigV4(t *testing.T) {
	s := NewS3Disk(S3Config{
		Endpoint:        "https://s3.us-east-1.amazonaws.com",
		Region:          "us-east-1",
		Bucket:          "mybucket",
		AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	})
	ts := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	uGet, err := s.presignedURLAt("uploads/report.pdf", 15*time.Minute, http.MethodGet, ts)
	if err != nil {
		t.Fatal(err)
	}
	uPut, err := s.presignedURLAt("uploads/report.pdf", 15*time.Minute, http.MethodPut, ts)
	if err != nil {
		t.Fatal(err)
	}
	if uGet == uPut {
		t.Fatal("GET and PUT presigned URLs must have distinct signatures")
	}
	for _, want := range []string{
		"https://s3.us-east-1.amazonaws.com/mybucket/uploads/report.pdf?",
		"X-Amz-Algorithm=AWS4-HMAC-SHA256",
		"X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20261215%2Fus-east-1%2Fs3%2Faws4_request",
		"X-Amz-Date=20261215T120000Z",
		"X-Amz-Expires=900",
		"X-Amz-SignedHeaders=host",
		"&X-Amz-Signature=",
	} {
		if !strings.Contains(uGet, want) {
			t.Errorf("presigned GET URL missing %q:\n%s", want, uGet)
		}
	}

	// Verify exact deterministic signature matches independent SigV4 computation
	canonicalQuery := "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20261215%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20261215T120000Z&X-Amz-Expires=900&X-Amz-SignedHeaders=host"
	canonicalReq := "GET\n/mybucket/uploads/report.pdf\n" + canonicalQuery + "\nhost:s3.us-east-1.amazonaws.com\n\nhost\nUNSIGNED-PAYLOAD"
	sts := "AWS4-HMAC-SHA256\n20261215T120000Z\n20261215/us-east-1/s3/aws4_request\n" + sha256Hex([]byte(canonicalReq))
	kDate := hmacSHA256([]byte("AWS4wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"), "20261215")
	kReg := hmacSHA256(kDate, "us-east-1")
	kSvc := hmacSHA256(kReg, "s3")
	kSign := hmacSHA256(kSvc, "aws4_request")
	wantSig := sha256Hex(nil)
	_ = wantSig
	if !strings.HasSuffix(uGet, "&X-Amz-Signature="+hexEncode(hmacSHA256(kSign, sts))) {
		t.Fatalf("unexpected SigV4 signature in %s", uGet)
	}
}

func hexEncode(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, c := range b {
		out[i*2] = digits[c>>4]
		out[i*2+1] = digits[c&0x0f]
	}
	return string(out)
}
