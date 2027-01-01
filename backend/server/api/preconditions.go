package api

import (
	"crypto/sha256"
	"encoding/hex"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// billingDomain names the refusals a workspace's plan decides, which the
// site routes by reason (FOUNDRY_PRO_REQUIRED and FOUNDRY_PLAN_ENDED:
// Settings › Plan).
const billingDomain = "billing.helix-db.com"

// foundryDomain names the refusals Foundry's site routes by reason.
const foundryDomain = "foundry.helix-db.com"

// refusal is a status of code saying msg, with the ErrorInfo front ends tell
// refusals apart by: its reason within domain, and the metadata they read.
// Without the detail (it can't be attached), it is the plain status.
func refusal(code codes.Code, domain, reason, msg string, metadata map[string]string) error {
	st := status.New(code, msg)
	detail, err := st.WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: domain, Metadata: metadata})
	if err != nil {
		return st.Err()
	}
	return detail.Err()
}

// billingPrecondition is a refusal the workspace's plan decides, named by reason.
func billingPrecondition(workspaceID, reason, msg string) error {
	return refusal(codes.FailedPrecondition, billingDomain, reason, msg, map[string]string{"workspace_id": workspaceID})
}

// foundryPrecondition is a refusal the owner can act on, named by reason.
func foundryPrecondition(workspaceID, reason, msg string) error {
	return refusal(codes.FailedPrecondition, foundryDomain, reason, msg, map[string]string{"workspace_id": workspaceID})
}

// hashToken is a token's SHA-256 in lowercase hex: what is stored and looked up.
func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
