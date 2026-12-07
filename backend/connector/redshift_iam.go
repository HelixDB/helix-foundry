package connector

import (
	"context"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/redshift"
	"github.com/aws/aws-sdk-go-v2/service/redshiftserverless"
)

// redshiftCredentialSeconds is how long Redshift's temporary password
// lasts, its least: it is used at once, to sign in, and a session outlives it.
const redshiftCredentialSeconds = 900

// iamLogin signs in through the customer's role: Helix's connector role
// assumes it with the workspace's external ID (the s3 kind's chain, which
// with probe first proves the role's trust requires that ID), and the
// role's session asks Redshift for a temporary password, which
// GetClusterCredentialsWithIAM (a cluster) or GetCredentials (a
// workgroup) gives for the database user mapped to the role, IAMR:<role
// name>. A refusal of the role, or of its right to those credentials, is
// the credential refused (*AuthError): it stays refused until someone
// changes the role.
func (k *redshiftKind) iamLogin(ctx context.Context, s RedshiftSettings, workspaceID string, probe bool) (user, password string, err error) {
	ep, ok := redshiftEndpointOf(s.Host)
	switch {
	case !ok:
		return "", "", invalid("an IAM role needs the cluster's or workgroup's own endpoint")
	case k.files == nil || k.files.hop1 == nil:
		return "", "", invalid(msgRedshiftNoRole)
	}
	creds, err := k.files.roleCredentials(ctx, s.Role.ARN, workspaceID, probe)
	if err != nil {
		var r *RefusedError
		if errors.As(err, &r) && apiCode(err) == "AccessDenied" {
			return "", "", rejectedCredential("Amazon Redshift", err, "%s", r.Message)
		}
		return "", "", err
	}
	if ep.Serverless {
		o := redshiftserverless.Options{Region: ep.Region, Credentials: creds, HTTPClient: k.files.awsHTTP(), Retryer: k.files.retryer()}
		if k.serverless != "" {
			o.BaseEndpoint = aws.String(k.serverless)
		}
		out, err := redshiftserverless.New(o).GetCredentials(ctx, &redshiftserverless.GetCredentialsInput{
			WorkgroupName: aws.String(ep.Name), DbName: aws.String(s.Database), DurationSeconds: aws.Int32(redshiftCredentialSeconds),
		})
		if err != nil {
			return "", "", redshiftCredentialsFailure(err, s, ep)
		}
		return aws.ToString(out.DbUser), aws.ToString(out.DbPassword), nil
	}
	o := redshift.Options{Region: ep.Region, Credentials: creds, HTTPClient: k.files.awsHTTP(), Retryer: k.files.retryer()}
	if k.redshift != "" {
		o.BaseEndpoint = aws.String(k.redshift)
	}
	out, err := redshift.New(o).GetClusterCredentialsWithIAM(ctx, &redshift.GetClusterCredentialsWithIAMInput{
		ClusterIdentifier: aws.String(ep.Name), DbName: aws.String(s.Database), DurationSeconds: aws.Int32(redshiftCredentialSeconds),
	})
	if err != nil {
		return "", "", redshiftCredentialsFailure(err, s, ep)
	}
	return aws.ToString(out.DbUser), aws.ToString(out.DbPassword), nil
}

// redshiftCredentialsFailure words Redshift's refusal of temporary
// credentials: a role without the right is refused for good, a cluster or
// workgroup the role's account lacks is named, and anything else is retried.
func redshiftCredentialsFailure(err error, s RedshiftSettings, ep redshiftEndpoint) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	what, action, resource := "cluster", "redshift:GetClusterCredentialsWithIAM", redshiftDBNameARN(s, ep)
	if ep.Serverless {
		what, action, resource = "workgroup", "redshift-serverless:GetCredentials", redshiftWorkgroupARN(s, ep)
	}
	switch code := apiCode(err); {
	case code == "AccessDenied" || code == "AccessDeniedException" || code == "UnauthorizedOperation" || code == "AccessDeniedFault":
		return rejectedCredential("Amazon Redshift", err, "the role may not get database credentials; allow %s on %s", action, resource)
	case code == "ClusterNotFound" || code == "ClusterNotFoundFault" || code == "ResourceNotFoundException":
		return refused(err, "the role's AWS account has no %s %s in %s; check the endpoint, and that the role is in the %s's account", what, ep.Name, ep.Region, what)
	case code == "ValidationException" || code == "InvalidParameterValue":
		return refused(err, "Redshift refused the request for database %s's credentials; check the database name", s.Database)
	}
	return refused(err, "Helix couldn't get database credentials from Redshift; Helix will retry")
}

// redshiftAccount is the role's AWS account, from its ARN.
func redshiftAccount(s RedshiftSettings) string {
	if s.Role == nil {
		return ""
	}
	if m := roleARNRE.FindStringSubmatch(s.Role.ARN); m != nil {
		return m[1]
	}
	return ""
}

// redshiftDBNameARN is the database a cluster's role may get credentials
// for, as an IAM policy names it.
func redshiftDBNameARN(s RedshiftSettings, ep redshiftEndpoint) string {
	return "arn:aws:redshift:" + ep.Region + ":" + redshiftAccount(s) + ":dbname:" + ep.Name + "/" + s.Database
}

// redshiftWorkgroupARN is the workgroup a role may get credentials for: a
// workgroup's ARN ends in its id, which the endpoint doesn't name.
func redshiftWorkgroupARN(s RedshiftSettings, ep redshiftEndpoint) string {
	account := ep.Account
	if account == "" {
		account = redshiftAccount(s)
	}
	return "arn:aws:redshift-serverless:" + ep.Region + ":" + account + ":workgroup/*"
}

// redshiftRoleUser is the database user Redshift maps a role to.
//
//	redshiftRoleUser("arn:aws:iam::123456789012:role/service/helix-foundry") // "IAMR:helix-foundry"
func redshiftRoleUser(arn string) string {
	return "IAMR:" + arn[strings.LastIndex(arn, "/")+1:]
}
