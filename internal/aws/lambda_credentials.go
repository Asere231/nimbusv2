package aws

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/funcs"
)

// executionRoleCredentials are what a handler calls AWS with: its
// execution role's temporary credentials, as real Lambda hands the runtime
// AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN
// (docs.aws.amazon.com/lambda/latest/dg/configuration-envvars-runtime.html).
//
// The key is the one sts:AssumeRole and instance metadata derive for the
// role (sessionKeyFor), which principal.go maps back to it -- so with
// --enforce-iam each call is decided by the role's policies AS THEY ARE
// when the call is made, and editing a policy needs no redeploy. Until
// this existed every handler got the key "nimbus" and ran as the account
// root.
//
// Decided when the container starts: a role that does not exist, or whose
// trust policy does not let lambda.amazonaws.com assume it, gives the
// handler a temporary key matching NO role, which principal.go refuses
// rather than treating as root. Real Lambda would refuse the CREATE
// instead ("The role defined for the function cannot be assumed by
// Lambda"); Nimbus accepts it, a stated divergence, because a create
// checking its role would break every configuration that names a role it
// has not made -- the tests here among them.
func (s *Server) executionRoleCredentials(fn *lambdaFunction, until time.Time) map[string]string {
	session := s.lambdaSessionToken(fn.Role, fn.FunctionArn, until)
	if s.lambdaMayAssume(fn.Role) {
		return map[string]string{
			"AWS_ACCESS_KEY_ID":     sessionKeyFor(fn.Role),
			"AWS_SECRET_ACCESS_KEY": stableID(fn.Role+"/secret", 40),
			"AWS_SESSION_TOKEN":     session,
		}
	}
	// Derived from the function rather than the role, so it can never be
	// the session key of a role that exists.
	unmatched := "ASIA" + strings.ToUpper(stableID("unassumable/"+fn.FunctionArn, 16))
	return map[string]string{
		"AWS_ACCESS_KEY_ID":     unmatched,
		"AWS_SECRET_ACCESS_KEY": stableID(unmatched+"/secret", 40),
		"AWS_SESSION_TOKEN":     session,
	}
}

// lambdaCredentialLife is how long a handler's credentials last. AWS does not
// publish its own figure; a function runs for fifteen minutes at the longest,
// and this is far above it, so a container is replaced twice a day at most.
const lambdaCredentialLife = 12 * time.Hour

// lambdaDeadline is when credentials made now run out. The zero time is never:
// with --persist a container outlives this process, and without a signing key
// the next one could not check a deadline this one had written.
func (s *Server) lambdaDeadline(now time.Time) time.Time {
	if s.signing == nil && s.cfg.DataDir != "" {
		return time.Time{}
	}
	return now.Add(lambdaCredentialLife)
}

// renewLambda starts a function again because its credentials are running out.
// It is called with the container's turn held, so nothing runs in it. See
// funcs/renew.go.
func (s *Server) renewLambda(ctx context.Context, old *funcs.Function) (*funcs.Function, error) {
	defer s.lambdaStarting(old.ResourceID)()
	if now := s.lambda.Get(old.ResourceID); now != old {
		if now == nil {
			return nil, errors.New("the function was deleted, or could not be started again")
		}
		return now, nil
	}
	fn, aerr := s.resolveQualified(lambdaName(old.ResourceID), lambdaQualifier(old.ResourceID, nil))
	if aerr != nil {
		return nil, errors.New(aerr.Message)
	}
	if fn.LastUpdateStatus == updateInProgress {
		return nil, errors.New("the function is still being updated")
	}
	image := fn.NimbusImage
	if image == "" {
		if image, aerr = lambdaImage(fn.Runtime, ""); aerr != nil {
			return nil, errors.New(aerr.Message)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := s.startContainer(ctx, fn, image); err != nil {
		return nil, err
	}
	return s.lambda.Get(old.ResourceID), nil
}

// lambdaMayAssume reports whether the role exists and trusts Lambda.
func (s *Server) lambdaMayAssume(roleARN string) bool {
	res, err := s.store.Get(roleARN)
	if err != nil || res.Type != typeRole {
		return false
	}
	var role iamRole
	if !s.loadResource(roleARN, &role) {
		return false
	}
	// There is no request here, so the condition context describes the
	// one the Lambda service would make: from loopback, over plain HTTP.
	stand := &http.Request{
		Method: http.MethodPost, URL: &url.URL{Path: "/"},
		RemoteAddr: "127.0.0.1:0", Header: http.Header{},
	}
	return s.serviceMayAssume(stand, "lambda.amazonaws.com", role).Allowed
}
