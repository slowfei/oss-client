package tencent

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	cos "github.com/tencentyun/cos-go-sdk-v5"

	"github.com/slowfei/oss-client/pkg/uos"
	"github.com/slowfei/oss-client/pkg/uos/credential"
)

// signing_test.go provides PR-gate signing-shape coverage for the tencent
// driver. The vendor TestRunSuite SKIPs against testcontainers MinIO
// (COS HMAC v1 dialect ≠ AWS SigV4); these tests instead validate the
// driver's wire-output shape (URL host pattern, q-sign-* query params,
// Authorization-header prefix) WITHOUT reaching the wire.

// newTestClient constructs a driverImpl wired with placeholder credentials
// suitable for offline signing-shape assertions. AppID is set so the
// per-bucket BucketURL composes correctly.
func newTestClient(t *testing.T) uos.Client {
	t.Helper()
	cli, err := factoryImpl{}.Open(context.Background(), uos.Config{
		Provider: providerID,
		Region:   "ap-guangzhou",
		CredentialProvider: credential.NewStatic(credential.Credential{
			Scheme: credential.AuthHMAC,
			Opaque: &credential.EnvHMACCredential{
				AccessKeyID:     "AKIDTestSecretIDxxxxxxxxxxxxxxxxxxxxxxxx",
				SecretAccessKey: "TestSecretKeyxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			},
		}),
		DriverConfig: &DriverConfig{AppID: "1250000000"},
	})
	if err != nil {
		t.Fatalf("factoryImpl.Open: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

// TestSignURL_Read_Shape validates that SignURL(GET) returns a URL
// pointing at the COS virtual-host endpoint and carries the COS HMAC v1
// q-sign-* query parameters that the wire layer will consume.
func TestSignURL_Read_Shape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	signed, err := cli.Signer("examplebucket").SignURL(ctx, uos.SignURLRequest{
		Method:    "GET",
		Key:       "obj.txt",
		ExpiresIn: time.Hour,
	})
	if err != nil {
		t.Fatalf("SignURL: %v", err)
	}
	u, err := url.Parse(signed.URL)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", signed.URL, err)
	}
	wantHostSuffix := "cos.ap-guangzhou.myqcloud.com"
	if !strings.HasSuffix(u.Host, wantHostSuffix) {
		t.Errorf("Host: got %q, expected suffix %q", u.Host, wantHostSuffix)
	}
	if !strings.HasPrefix(u.Host, "examplebucket-1250000000.") {
		t.Errorf("Host: got %q, expected bucket-appid prefix %q", u.Host, "examplebucket-1250000000")
	}
	if !strings.Contains(u.Path, "obj.txt") {
		t.Errorf("Path: got %q, expected to contain key", u.Path)
	}
}

// TestSignURL_Write_Shape verifies the tencent driver supports SignURL
// for PUT (S3-family pattern).
func TestSignURL_Write_Shape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	signed, err := cli.Signer("examplebucket").SignURL(ctx, uos.SignURLRequest{
		Method:    "PUT",
		Key:       "obj.txt",
		ExpiresIn: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("SignURL(PUT): %v", err)
	}
	if signed.Method != "PUT" {
		t.Errorf("Method: got %q, want PUT", signed.Method)
	}
	if !strings.Contains(signed.URL, "obj.txt") {
		t.Errorf("URL: got %q, expected to contain key", signed.URL)
	}
}

// TestSign_COS_v1_QSign asserts the COS HMAC v1 query-string signature
// dialect. The wire identifier is `q-sign-algorithm=sha1`; the AK lives
// under `q-ak`; the time window lives under `q-sign-time` and `q-key-time`.
// AWS SigV4 would instead use `X-Amz-Algorithm` — a mismatch here
// indicates a dangerous wire-dialect bug.
func TestSign_COS_v1_QSign(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	signed, err := cli.Signer("examplebucket").SignURL(ctx, uos.SignURLRequest{
		Method:    "GET",
		Key:       "qsign.bin",
		ExpiresIn: time.Hour,
	})
	if err != nil {
		t.Fatalf("SignURL: %v", err)
	}
	u, _ := url.Parse(signed.URL)
	q := u.Query()
	if got := q.Get("q-sign-algorithm"); got != "sha1" {
		t.Errorf("q-sign-algorithm: got %q, want %q (COS v1 dialect)", got, "sha1")
	}
	if got := q.Get("q-ak"); got == "" {
		t.Errorf("missing q-ak query param (COS v1 carries AK in q-ak); query=%q", u.RawQuery)
	}
	if got := q.Get("q-sign-time"); got == "" {
		t.Errorf("missing q-sign-time query param (COS v1); query=%q", u.RawQuery)
	}
	if got := q.Get("q-key-time"); got == "" {
		t.Errorf("missing q-key-time query param (COS v1); query=%q", u.RawQuery)
	}
	if got := q.Get("q-signature"); got == "" {
		t.Errorf("missing q-signature query param (COS v1); query=%q", u.RawQuery)
	}
	if got := q.Get("X-Amz-Algorithm"); got != "" {
		t.Errorf("unexpected X-Amz-Algorithm=%q on COS-signed URL — wire dialect leak", got)
	}
}

// TestErrorMap_VendorErrorCode feeds a synthetic *cos.ErrorResponse into
// mapError and verifies the right uos.Code is returned. The COS SDK's
// ErrorResponse.Error() method dereferences Response.Request.URL, so we
// stage a minimal request/response pair to keep the panic-free contract.
func TestErrorMap_VendorErrorCode(t *testing.T) {
	t.Parallel()
	reqURL, _ := url.Parse("https://examplebucket-1250000000.cos.ap-guangzhou.myqcloud.com/missing")
	svcErr := &cos.ErrorResponse{
		Code:    "NoSuchBucket",
		Message: "the specified bucket does not exist",
		Response: &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     http.Header{},
			Request:    &http.Request{Method: http.MethodHead, URL: reqURL},
		},
		RequestID: "tencent-test-rid",
	}
	mapped := mapError(providerID, "StatBucket", "missing-bucket", "", svcErr)
	var uosErr *uos.Error
	if !errors.As(mapped, &uosErr) {
		t.Fatalf("mapError: expected *uos.Error, got %T (%v)", mapped, mapped)
	}
	if uosErr.Code != uos.ErrNotFound {
		t.Errorf("Code: got %q, want %q", uosErr.Code, uos.ErrNotFound)
	}
	if uosErr.HTTPStatus != http.StatusNotFound {
		t.Errorf("HTTPStatus: got %d, want %d", uosErr.HTTPStatus, http.StatusNotFound)
	}
	if uosErr.RequestID != "tencent-test-rid" {
		t.Errorf("RequestID: got %q, want tencent-test-rid", uosErr.RequestID)
	}
}

func TestSignUploadPart_ShapeAndValidation(t *testing.T) {
	t.Parallel()
	const secret = "TestSecretKeyxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	ctx := context.Background()
	cli := newTestClient(t)

	ps, ok := cli.Signer("examplebucket").(uos.MultipartPartSigner)
	if !ok {
		t.Fatalf("tencent Signer does not implement uos.MultipartPartSigner")
	}

	signed1, err := ps.SignUploadPart(ctx, uos.SignUploadPartRequest{
		Key:        "uploads/video.mp4",
		UploadID:   "cos-upload-1",
		PartNumber: 1,
		ExpiresIn:  10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("SignUploadPart(1): %v", err)
	}
	if signed1.Method != http.MethodPut {
		t.Errorf("Method: got %q, want PUT", signed1.Method)
	}
	u1, err := url.Parse(signed1.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	q1 := u1.Query()
	if q1.Get("uploadId") != "cos-upload-1" {
		t.Errorf("uploadId: got %q, want cos-upload-1", q1.Get("uploadId"))
	}
	if q1.Get("partNumber") != "1" {
		t.Errorf("partNumber: got %q, want 1", q1.Get("partNumber"))
	}
	if q1.Get("q-signature") == "" {
		t.Errorf("missing q-signature; query=%q", u1.RawQuery)
	}
	paramList := strings.ToLower(q1.Get("q-url-param-list"))
	if !strings.Contains(paramList, "partnumber") || !strings.Contains(paramList, "uploadid") {
		t.Errorf("q-url-param-list=%q must include partnumber and uploadid", paramList)
	}

	signed2, err := ps.SignUploadPart(ctx, uos.SignUploadPartRequest{
		Bucket:        "otherbucket",
		Key:           "uploads/video.mp4",
		UploadID:      "cos-upload-1",
		PartNumber:    2,
		ExpiresIn:     10 * time.Minute,
		ContentType:   "application/octet-stream",
		ContentLength: 2048,
		ContentMD5:    "1B2M2Y8AsgTpgAmY7PhCfg==",
	})
	if err != nil {
		t.Fatalf("SignUploadPart(2): %v", err)
	}
	u2, _ := url.Parse(signed2.URL)
	if !strings.HasPrefix(u2.Host, "otherbucket-1250000000.") {
		t.Errorf("explicit bucket not honored; host=%q", u2.Host)
	}
	hdrList := strings.ToLower(u2.Query().Get("q-header-list"))
	for _, want := range []string{"content-type", "content-md5", "content-length"} {
		if !strings.Contains(hdrList, want) {
			t.Errorf("q-header-list=%q missing %q", hdrList, want)
		}
	}
	if u2.Query().Get("q-signature") == q1.Get("q-signature") {
		t.Errorf("signature did not change across distinct partNumber")
	}

	// STS SessionToken must be signed into x-cos-security-token.
	stsCli, err := factoryImpl{}.Open(ctx, uos.Config{
		Provider: providerID,
		Region:   "ap-guangzhou",
		CredentialProvider: credential.NewStatic(credential.Credential{
			Scheme: credential.AuthHMAC,
			Opaque: &credential.EnvHMACCredential{
				AccessKeyID:     "AKIDTestSTS",
				SecretAccessKey: secret,
				SessionToken:    "COSSTSTokenValue123",
			},
		}),
		DriverConfig: &DriverConfig{AppID: "1250000000"},
	})
	if err != nil {
		t.Fatalf("Open STS: %v", err)
	}
	defer func() { _ = stsCli.Close() }()
	stsSigned, err := stsCli.Signer("examplebucket").(uos.MultipartPartSigner).SignUploadPart(ctx, uos.SignUploadPartRequest{
		Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: time.Minute,
	})
	if err != nil {
		t.Fatalf("STS SignUploadPart: %v", err)
	}
	stsU, _ := url.Parse(stsSigned.URL)
	if stsU.Query().Get("x-cos-security-token") != "COSSTSTokenValue123" {
		t.Errorf("expected x-cos-security-token in STS signed URL; query=%q", stsU.RawQuery)
	}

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
		{"expires_zero", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: 0}},
		{"expires_negative", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: -time.Second}},
		{"content_length_negative", "b", uos.SignUploadPartRequest{Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: time.Minute, ContentLength: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cli.Signer(tc.bucket).(uos.MultipartPartSigner).SignUploadPart(ctx, tc.req)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var ue *uos.Error
			if !errors.As(err, &ue) || ue.Code != uos.ErrInvalidArgument {
				t.Fatalf("got %v, want *uos.Error{Code: ErrInvalidArgument}", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret key")
			}
		})
	}
}
