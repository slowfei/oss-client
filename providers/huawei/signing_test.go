package huawei

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/huaweicloud/huaweicloud-sdk-go-obs/obs"

	"github.com/slowfei/oss-client/pkg/uos"
	"github.com/slowfei/oss-client/pkg/uos/credential"
)

// signing_test.go provides PR-gate signing-shape coverage for the huawei
// driver. The vendor TestRunSuite SKIPs against testcontainers MinIO
// (OBS HMAC dialect ≠ AWS SigV4); these tests instead validate the
// driver's wire-output shape (URL host pattern, query parameters,
// Authorization-header prefix) WITHOUT reaching the wire.

// newTestClient constructs a driverImpl wired with placeholder credentials
// suitable for offline signing-shape assertions. Endpoint is mandatory
// for the huawei driver per its strict region/endpoint pairing rule.
func newTestClient(t *testing.T) uos.Client {
	t.Helper()
	cli, err := factoryImpl{}.Open(context.Background(), uos.Config{
		Provider: providerID,
		Region:   "cn-north-4",
		Endpoint: "https://obs.cn-north-4.myhuaweicloud.com",
		CredentialProvider: credential.NewStatic(credential.Credential{
			Scheme: credential.AuthHMAC,
			Opaque: &credential.EnvHMACCredential{
				AccessKeyID:     "HWTestAccessKeyIdxxxxxxxxxxxxxxxx",
				SecretAccessKey: "HWTestSecretAccessKeyxxxxxxxxxxxxxxxxxxxxx",
			},
		}),
	})
	if err != nil {
		t.Fatalf("factoryImpl.Open: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

// TestSignURL_Read_Shape validates that SignURL(GET) returns a URL
// pointing at the OBS virtual-host endpoint and carries the OBS query
// parameters that the wire layer will consume.
func TestSignURL_Read_Shape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	signed, err := cli.Signer("test-bucket").SignURL(ctx, uos.SignURLRequest{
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
	wantHostSuffix := "obs.cn-north-4.myhuaweicloud.com"
	if !strings.Contains(u.Host, wantHostSuffix) {
		t.Errorf("Host: got %q, expected to contain %q", u.Host, wantHostSuffix)
	}
	if !strings.Contains(u.Host, "test-bucket") && !strings.Contains(u.Path, "test-bucket") {
		t.Errorf("URL: got host=%q path=%q, expected bucket name in host or path", u.Host, u.Path)
	}
	if !strings.Contains(u.Path, "obj.txt") {
		t.Errorf("Path: got %q, expected to contain key", u.Path)
	}
	q := u.Query()
	// OBS v2 (default) presigned URLs carry AWSAccessKeyId + Signature + Expires
	// query params — note the SDK keeps the legacy "AWSAccessKeyId" field
	// name for v2 SigV2 compatibility, NOT "AccessKeyId" or "OBSAccessKeyId".
	if q.Get("AWSAccessKeyId") == "" {
		t.Errorf("expected AWSAccessKeyId query param (OBS v2 dialect); query=%q", u.RawQuery)
	}
	if q.Get("Signature") == "" {
		t.Errorf("expected Signature query param (OBS v2 dialect); query=%q", u.RawQuery)
	}
	if q.Get("Expires") == "" {
		t.Errorf("expected Expires query param (OBS v2 dialect); query=%q", u.RawQuery)
	}
}

// TestSignURL_Write_Shape verifies the huawei driver supports SignURL
// for PUT (S3-family pattern).
func TestSignURL_Write_Shape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	signed, err := cli.Signer("test-bucket").SignURL(ctx, uos.SignURLRequest{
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

// TestSign_OBS_v2_AuthHeader exercises the OBS SDK's signer via SignURL.
// OBS v2 is query-signed (signature in the URL); the canonical signal is
// the AccessKeyId / Signature / Expires query trio. AWS SigV4 would
// instead use X-Amz-Algorithm — a mismatch here indicates a wire-dialect
// bug.
func TestSign_OBS_v2_AuthHeader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := newTestClient(t)

	signed, err := cli.Signer("test-bucket").SignURL(ctx, uos.SignURLRequest{
		Method:    "GET",
		Key:       "auth-shape.bin",
		ExpiresIn: time.Minute,
	})
	if err != nil {
		t.Fatalf("SignURL: %v", err)
	}
	u, _ := url.Parse(signed.URL)
	q := u.Query()
	if q.Get("AWSAccessKeyId") != "HWTestAccessKeyIdxxxxxxxxxxxxxxxx" {
		t.Errorf("AWSAccessKeyId: got %q, want test AK", q.Get("AWSAccessKeyId"))
	}
	if got := q.Get("X-Amz-Algorithm"); got != "" {
		t.Errorf("unexpected X-Amz-Algorithm=%q on OBS-signed URL — wire dialect leak", got)
	}
}

// TestErrorMap_VendorErrorCode feeds a synthetic obs.ObsError into
// mapError and verifies the right uos.Code is returned.
func TestErrorMap_VendorErrorCode(t *testing.T) {
	t.Parallel()
	obsErr := obs.ObsError{
		BaseModel: obs.BaseModel{
			StatusCode: 404,
			RequestId:  "obs-test-rid",
		},
		Code:    "NoSuchBucket",
		Message: "the specified bucket does not exist",
	}
	mapped := mapError(providerID, "StatBucket", "missing-bucket", "", obsErr)
	var uosErr *uos.Error
	if !errors.As(mapped, &uosErr) {
		t.Fatalf("mapError: expected *uos.Error, got %T (%v)", mapped, mapped)
	}
	if uosErr.Code != uos.ErrNotFound {
		t.Errorf("Code: got %q, want %q", uosErr.Code, uos.ErrNotFound)
	}
	if uosErr.HTTPStatus != 404 {
		t.Errorf("HTTPStatus: got %d, want 404", uosErr.HTTPStatus)
	}
	if uosErr.RequestID != "obs-test-rid" {
		t.Errorf("RequestID: got %q, want obs-test-rid", uosErr.RequestID)
	}
}

func TestSignUploadPart_ShapeAndValidation(t *testing.T) {
	t.Parallel()
	const secret = "HWTestSecretAccessKeyxxxxxxxxxxxxxxxxxxxxx"
	ctx := context.Background()
	cli := newTestClient(t)

	ps, ok := cli.Signer("test-bucket").(uos.MultipartPartSigner)
	if !ok {
		t.Fatalf("huawei Signer does not implement uos.MultipartPartSigner")
	}

	signed1, err := ps.SignUploadPart(ctx, uos.SignUploadPartRequest{
		Key:        "uploads/video.mp4",
		UploadID:   "obs-upload-1",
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
	if q1.Get("uploadId") != "obs-upload-1" {
		t.Errorf("uploadId: got %q, want obs-upload-1", q1.Get("uploadId"))
	}
	if q1.Get("partNumber") != "1" {
		t.Errorf("partNumber: got %q, want 1", q1.Get("partNumber"))
	}
	if q1.Get("Signature") == "" {
		t.Errorf("missing Signature; query=%q", u1.RawQuery)
	}

	signed2, err := ps.SignUploadPart(ctx, uos.SignUploadPartRequest{
		Bucket:        "explicit-bucket",
		Key:           "uploads/video.mp4",
		UploadID:      "obs-upload-1",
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
	if !strings.HasPrefix(u2.Host, "explicit-bucket.") {
		t.Errorf("explicit bucket not honored; host=%q", u2.Host)
	}
	if u2.Query().Get("Signature") == q1.Get("Signature") {
		t.Errorf("signature did not change across distinct partNumber")
	}

	// Verify V4 signature mode signs uploadId/partNumber and headers.
	v4Cli, err := factoryImpl{}.Open(ctx, uos.Config{
		Provider: providerID,
		Region:   "cn-north-4",
		Endpoint: "https://obs.cn-north-4.myhuaweicloud.com",
		CredentialProvider: credential.NewStatic(credential.Credential{
			Scheme: credential.AuthHMAC,
			Opaque: &credential.EnvHMACCredential{
				AccessKeyID:     "HWTestAccessKeyIdxxxxxxxxxxxxxxxx",
				SecretAccessKey: secret,
			},
		}),
		DriverConfig: &DriverConfig{Signature: "v4"},
	})
	if err != nil {
		t.Fatalf("Open v4: %v", err)
	}
	defer func() { _ = v4Cli.Close() }()
	v4Signed, err := v4Cli.Signer("test-bucket").(uos.MultipartPartSigner).SignUploadPart(ctx, uos.SignUploadPartRequest{
		Key:           "uploads/video.mp4",
		UploadID:      "obs-upload-1",
		PartNumber:    3,
		ExpiresIn:     5 * time.Minute,
		ContentType:   "application/octet-stream",
		ContentLength: 512,
	})
	if err != nil {
		t.Fatalf("v4 SignUploadPart: %v", err)
	}
	v4U, _ := url.Parse(v4Signed.URL)
	if v4U.Query().Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Errorf("v4 X-Amz-Algorithm: got %q", v4U.Query().Get("X-Amz-Algorithm"))
	}
	v4Hdrs := strings.ToLower(v4U.Query().Get("X-Amz-SignedHeaders"))
	if !strings.Contains(v4Hdrs, "content-type") || !strings.Contains(v4Hdrs, "content-length") {
		t.Errorf("v4 X-Amz-SignedHeaders=%q missing content-type/content-length", v4Hdrs)
	}

	// Closed client returns ErrInvalidArgument instead of panicking.
	closedCli := newTestClient(t)
	_ = closedCli.Close()
	if _, err := closedCli.Signer("b").(uos.MultipartPartSigner).SignUploadPart(ctx, uos.SignUploadPartRequest{
		Key: "k", UploadID: "u", PartNumber: 1, ExpiresIn: time.Minute,
	}); err == nil {
		t.Fatalf("expected error on closed client")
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
