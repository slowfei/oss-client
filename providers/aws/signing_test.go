package aws

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/slowfei/oss-client/pkg/uos"
	"github.com/slowfei/oss-client/pkg/uos/credential"
)

const (
	testAWSAccessKey = "AKIATESTACCESSKEY1234"
	testAWSSecretKey = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYTESTSECRETKEY"
	testAWSToken     = "FwoGZXIvYXdzTESTSESSIONTOKEN9999"
)

func newTestClient(t *testing.T) uos.Client {
	t.Helper()
	cli, err := factoryImpl{}.Open(context.Background(), uos.Config{
		Provider: providerID,
		Region:   "us-east-1",
		CredentialProvider: credential.NewStatic(credential.Credential{
			Scheme: credential.AuthHMAC,
			Opaque: &credential.EnvHMACCredential{
				AccessKeyID:     testAWSAccessKey,
				SecretAccessKey: testAWSSecretKey,
				SessionToken:    testAWSToken,
			},
		}),
	})
	if err != nil {
		t.Fatalf("factoryImpl.Open: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

func assertNoSecretLeak(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(s, testAWSSecretKey) {
		t.Fatalf("output leaked secret access key")
	}
	if strings.Contains(s, testAWSToken) {
		t.Fatalf("output leaked session token")
	}
}

func TestSignUploadPart_ShapeAndSignatureBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	ps, ok := cli.Signer("test-bucket").(uos.MultipartPartSigner)
	if !ok {
		t.Fatalf("aws Signer does not implement uos.MultipartPartSigner")
	}

	signed1, err := ps.SignUploadPart(ctx, uos.SignUploadPartRequest{
		Key:        "uploads/video.mp4",
		UploadID:   "upload-id-abc",
		PartNumber: 1,
		ExpiresIn:  10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("SignUploadPart(1): %v", err)
	}
	if signed1.Method != http.MethodPut {
		t.Errorf("Method: got %q, want PUT", signed1.Method)
	}
	if !signed1.ExpiresAt.After(time.Now()) {
		t.Errorf("ExpiresAt must be in the future, got %v", signed1.ExpiresAt)
	}
	u1, err := url.Parse(signed1.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	q1 := u1.Query()
	if q1.Get("uploadId") != "upload-id-abc" {
		t.Errorf("uploadId: got %q, want upload-id-abc", q1.Get("uploadId"))
	}
	if q1.Get("partNumber") != "1" {
		t.Errorf("partNumber: got %q, want 1", q1.Get("partNumber"))
	}
	if q1.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Errorf("X-Amz-Algorithm: got %q, want AWS4-HMAC-SHA256", q1.Get("X-Amz-Algorithm"))
	}
	if q1.Get("X-Amz-Signature") == "" {
		t.Errorf("missing X-Amz-Signature; query=%q", u1.RawQuery)
	}
	if q1.Get("X-Amz-Security-Token") != testAWSToken {
		t.Errorf("expected X-Amz-Security-Token in presigned query")
	}

	// Changing partNumber or uploadId must alter the signature.
	signed2, err := ps.SignUploadPart(ctx, uos.SignUploadPartRequest{
		Bucket:     "explicit-bucket",
		Key:        "uploads/video.mp4",
		UploadID:   "upload-id-abc",
		PartNumber: 2,
		ExpiresIn:  10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("SignUploadPart(2): %v", err)
	}
	u2, _ := url.Parse(signed2.URL)
	if !strings.Contains(u2.Host, "explicit-bucket") {
		t.Errorf("explicit bucket not honored; host=%q", u2.Host)
	}
	if u2.Query().Get("partNumber") != "2" {
		t.Errorf("partNumber: got %q, want 2", u2.Query().Get("partNumber"))
	}
	if u2.Query().Get("X-Amz-Signature") == q1.Get("X-Amz-Signature") {
		t.Errorf("signature did not change across distinct partNumber")
	}
}

func TestSignUploadPart_OptionalHeaders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	ps, ok := cli.Signer("test-bucket").(uos.MultipartPartSigner)
	if !ok {
		t.Fatalf("aws Signer does not implement uos.MultipartPartSigner")
	}
	sum := md5.Sum([]byte("part-body"))
	md5B64 := base64.StdEncoding.EncodeToString(sum[:])

	signed, err := ps.SignUploadPart(ctx, uos.SignUploadPartRequest{
		Key:           "uploads/file.bin",
		UploadID:      "up-1",
		PartNumber:    3,
		ExpiresIn:     5 * time.Minute,
		ContentType:   "application/octet-stream",
		ContentLength: 9,
		ContentMD5:    md5B64,
	})
	if err != nil {
		t.Fatalf("SignUploadPart with headers: %v", err)
	}
	u, _ := url.Parse(signed.URL)
	signedHdrs := strings.ToLower(u.Query().Get("X-Amz-SignedHeaders"))
	for _, want := range []string{"content-length", "content-md5", "content-type"} {
		if !strings.Contains(signedHdrs, want) {
			t.Errorf("X-Amz-SignedHeaders=%q missing %q", signedHdrs, want)
		}
	}
	if got := signed.Headers.Get("Content-MD5"); got != md5B64 {
		t.Errorf("Headers Content-MD5: got %q, want %q", got, md5B64)
	}
	if got := signed.Headers.Get("Content-Type"); got != "application/octet-stream" {
		t.Errorf("Headers Content-Type: got %q, want application/octet-stream", got)
	}
	if got := signed.Headers.Get("Content-Length"); got != "9" {
		t.Errorf("Headers Content-Length: got %q, want 9; headers=%v", got, signed.Headers)
	}
}

func TestSignUploadPart_ValidationAndRedaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	cases := []struct {
		name   string
		bucket string
		req    uos.SignUploadPartRequest
	}{
		{"empty_bucket", "", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: time.Minute}},
		{"empty_key", "b", uos.SignUploadPartRequest{UploadID: "u", PartNumber: 1, ExpiresIn: time.Minute}},
		{"empty_upload_id", "b", uos.SignUploadPartRequest{Key: "k", PartNumber: 1, ExpiresIn: time.Minute}},
		{"part_zero", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 0, ExpiresIn: time.Minute}},
		{"part_negative", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: -1, ExpiresIn: time.Minute}},
		{"part_over_max", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 10001, ExpiresIn: time.Minute}},
		{"expires_zero", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: 0}},
		{"expires_negative", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: -time.Second}},
		{"content_length_negative", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: time.Minute, ContentLength: -5}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps, ok := cli.Signer(tc.bucket).(uos.MultipartPartSigner)
			if !ok {
				t.Fatalf("aws Signer does not implement uos.MultipartPartSigner")
			}
			_, err := ps.SignUploadPart(ctx, tc.req)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			var ue *uos.Error
			if !errors.As(err, &ue) || ue.Code != uos.ErrInvalidArgument {
				t.Fatalf("got %v, want *uos.Error{Code: ErrInvalidArgument}", err)
			}
			assertNoSecretLeak(t, err.Error())
		})
	}
}
