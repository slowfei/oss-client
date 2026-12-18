package uos

import "context"

// MultipartPartSigner is an optional interface implemented by Signer views
// (returned by Client.Signer(bucket)) for providers that support presigning
// individual multipart upload parts as HTTP PUT URLs (S3-family UploadPart).
//
// Callers discover support via a type assertion on the Signer returned by
// Client.Signer:
//
//	ps, ok := client.Signer(bucket).(uos.MultipartPartSigner)
//	if !ok {
//	    // provider does not support presigned UploadPart URLs
//	}
//
// Providers whose upload protocol is not S3-style presigned PUT per part
// (for example GCS resumable uploads, Azure Block Blob SAS staging, Qiniu
// Kodo Upload Token, and Upyun FORM upload) intentionally do NOT implement
// this interface.
//
// # Compatibility and frozen-set status
//
// MultipartPartSigner is an additive structural interface rather than an
// addition to the three frozen sets pinned by TestFrozenSurface (Codes,
// Capabilities, DirectGrantModes). Existing Client, Signer, and
// MultipartService interfaces remain unchanged.
type MultipartPartSigner interface {
	// SignUploadPart returns a presigned HTTP PUT SignedURL bound to the
	// specified multipart upload (UploadID) and 1-based PartNumber.
	//
	// Drivers reject missing bucket/key/uploadId, non-positive or out-of-range
	// PartNumber, non-positive ExpiresIn, and negative ContentLength with
	// *Error{Code: ErrInvalidArgument}.
	SignUploadPart(ctx context.Context, req SignUploadPartRequest) (*SignedURL, error)
}
