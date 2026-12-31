package aws

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// orgCall is one call to AWS Organizations.
func orgCall(t *testing.T, s *Server, key, action, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-amz-json-1.1")
	r.Header.Set("X-Amz-Target", organizationsPrefix+action)
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/20261227/us-east-1/organizations/aws4_request, SignedHeaders=host, Signature=0")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	var doc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)
	return rec.Code, doc
}

func mustOrg(t *testing.T, s *Server, action, body string) map[string]any {
	t.Helper()
	code, doc := orgCall(t, s, "nimbus", action, body)
	if code != 200 {
		t.Fatalf("%s %s: %d %v", action, body, code, doc)
	}
	return doc
}

func orgFails(t *testing.T, s *Server, action, body, code string) {
	t.Helper()
	if status, doc := orgCall(t, s, "nimbus", action, body); status != 400 || doc["__type"] != code {
		t.Errorf("%s %s: %d %v, want %s", action, body, status, doc, code)
	}
}

// newMember makes an account in the organization, and the organization.
func newMember(t *testing.T, s *Server, name string) string {
	t.Helper()
	if s.organization() == nil {
		mustOrg(t, s, "CreateOrganization", `{}`)
	}
	out := objMap(mustOrg(t, s, "CreateAccount", `{"AccountName":"`+name+`","Email":"`+name+`@example.com"}`)["CreateAccountStatus"])
	if out["State"] != "SUCCEEDED" {
		t.Fatal(out)
	}
	return str(out["AccountId"])
}

// assumeIn takes a role and returns its key and token.
func assumeIn(t *testing.T, s *Server, key, token, arn string) (string, string) {
	t.Helper()
	code, body := signedAs(t, s, "sts", key, token, "Action=AssumeRole&RoleSessionName=test&RoleArn="+url.QueryEscape(arn))
	if code != 200 {
		t.Fatalf("assuming %s as %s: %d %s", arn, key, code, body)
	}
	return inXML(body, "AccessKeyId"), inXML(body, "SessionToken")
}

func iamForms(t *testing.T, s *Server, key string, forms ...string) {
	t.Helper()
	for _, form := range forms {
		if code, body := signedAs(t, s, "iam", key, "", form); code != 200 {
			t.Fatalf("%s: %d %s", form, code, body)
		}
	}
}

func aRole(name, trusts string) string {
	return "Action=CreateRole&RoleName=" + name + "&AssumeRolePolicyDocument=" +
		url.QueryEscape(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"`+trusts+`"},"Action":"sts:AssumeRole"}]}`)
}

func mayDo(role, action, resource string) string {
	return "Action=PutRolePolicy&RoleName=" + role + "&PolicyName=" + strings.ReplaceAll(action, ":", "-") + "&PolicyDocument=" +
		url.QueryEscape(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"`+action+`","Resource":"`+resource+`"}]}`)
}

func TestAnAccountHasItsOwnResources(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	if len(dev) != 12 || dev == DefaultAccountID {
		t.Fatal(dev)
	}
	who := func(key, token string) string {
		_, body := signedAs(t, s, "sts", key, token, "Action=GetCallerIdentity")
		return inXML(body, "Arn") + " " + inXML(body, "Account")
	}
	if got := who(dev, ""); got != "arn:aws:iam::"+dev+":root "+dev {
		t.Error(got)
	}
	if got := who(DefaultAccountID, ""); got != "arn:aws:iam::000000000000:root 000000000000" {
		t.Error(got)
	}
	vpcs := func(key string) int {
		_, body := signedAs(t, s, "ec2", key, "", "Action=DescribeVpcs")
		return strings.Count(body, "<vpcId>")
	}
	if code, body := signedAs(t, s, "ec2", dev, "", "Action=CreateVpc&CidrBlock=10.0.0.0/16"); code != 200 {
		t.Fatal(body)
	}
	if vpcs(dev) != 1 || vpcs("nimbus") != 0 {
		t.Errorf("%d in dev, %d in the first", vpcs(dev), vpcs("nimbus"))
	}
	// The way in that comes with the account: its role trusts the first one.
	role := "arn:aws:iam::" + dev + ":role/OrganizationAccountAccessRole"
	key, token := assumeIn(t, s, "nimbus", "", role)
	if got := who(key, token); got != role+" "+dev {
		t.Error(got)
	}
	if code, body := signedAs(t, s, "ec2", key, token, "Action=DescribeVpcs"); code != 200 || !strings.Contains(body, "10.0.0.0/16") {
		t.Error(code, body)
	}
	// A bucket's name is one in the world.
	defer func() {
		for owner, want := range map[string]int{dev: 200, DefaultAccountID: 403, "": 200} {
			r := httptest.NewRequest("PUT", "/shared/k", strings.NewReader("x"))
			r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+dev+"/20261227/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=0")
			r.Header.Set("x-amz-expected-bucket-owner", owner)
			rec := httptest.NewRecorder()
			if s.ServeHTTP(rec, r); rec.Code != want {
				t.Errorf("expecting the owner %q: %d", owner, rec.Code)
			}
		}
	}()
	put := func(key, path, body string) int { return asKey(t, s, key, "s3", "PUT", path, body).Code }
	if put(dev, "/shared", "") != 200 || put(dev, "/shared", "") != 200 {
		t.Error("dev cannot make its bucket")
	}
	if rec := asKey(t, s, "nimbus", "s3", "PUT", "/shared", ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "BucketAlreadyExists") {
		t.Error(rec.Code, rec.Body)
	}
	for key, want := range map[string]bool{dev: true, "nimbus": false} {
		if got := strings.Contains(asKey(t, s, key, "s3", "GET", "/", "").Body.String(), "shared"); got != want {
			t.Errorf("%s lists it: %v", key, got)
		}
	}
}

func TestAnotherAccountNeedsBothSidesToSayYes(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	iamForms(t, s, "nimbus", aRole("reader", "*"), mayDo("reader", "s3:GetObject", "arn:aws:s3:::shared/*"), aRole("idle", "*"), aRole("wide", "*"), mayDo("wide", "s3:*", "*"))
	for _, path := range []string{"/shared", "/shared/a", "/shared/b"} {
		if rec := asKey(t, s, dev, "s3", "PUT", path, map[bool]string{true: "bytes"}[path != "/shared"]); rec.Code != 200 {
			t.Fatal(rec.Body)
		}
	}
	get := func(key, path string) (int, string) {
		rec := asKey(t, s, key, "s3", "GET", path, "")
		return rec.Code, rec.Body.String()
	}
	if code, body := get("reader", "/shared/a"); code != 403 || !strings.Contains(body, "it belongs to account "+dev) {
		t.Error(code, body)
	}
	if code, _ := get("nimbus", "/shared/a"); code != 403 {
		t.Error("the first account's root is nobody's root in another", code)
	}
	policy := func(principal, effect string) {
		t.Helper()
		doc := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":%q},"Action":"s3:GetObject","Resource":"arn:aws:s3:::shared/*"}%s]}`, principal, effect)
		if rec := asKey(t, s, dev, "s3", "PUT", "/shared?policy", doc); rec.Code != 204 && rec.Code != 200 {
			t.Fatal(rec.Code, rec.Body)
		}
	}
	reader := "arn:aws:iam::000000000000:role/reader"
	for _, principal := range []string{reader, DefaultAccountID, "arn:aws:iam::000000000000:root", "*"} {
		policy(principal, "")
		if code, body := get("reader", "/shared/a"); code != 200 || body != "bytes" {
			t.Errorf("%s: %d %s", principal, code, body)
		}
		if code, _ := get("idle", "/shared/a"); code != 403 {
			t.Errorf("%s: a role whose own policies say nothing reads it: %d", principal, code)
		}
		if code, _ := get("nimbus", "/shared/a"); (code == 200) != (principal != reader) {
			t.Errorf("%s: the root: %d", principal, code)
		}
	}
	policy(reader, `,{"Effect":"Deny","Principal":{"AWS":"000000000000"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::shared/b"}`)
	if code, body := get("reader", "/shared/b"); code != 403 || !strings.Contains(body, "explicitly denies") {
		t.Error(code, body)
	}
	// Open to the world, and the bucket's own block says that is for nobody
	// outside its account.
	policy("*", "")
	block := func(on string) {
		asKey(t, s, dev, "s3", "PUT", "/shared?publicAccessBlock", "<PublicAccessBlockConfiguration><RestrictPublicBuckets>"+on+"</RestrictPublicBuckets></PublicAccessBlockConfiguration>")
	}
	block("true")
	if code, body := get("reader", "/shared/a"); code != 403 || !strings.Contains(body, "public access block") {
		t.Error(code, body)
	}
	policy(reader, "")
	if code, body := get("reader", "/shared/a"); code != 200 {
		t.Error("a policy that names who may is not public", code, body)
	}
	block("false")
	policy(dev, "")
	if code, _ := get("reader", "/shared/a"); code != 403 {
		t.Error("a grant to the owner's own account lets another in")
	}

	// A copy out of another account's bucket asks there.
	copyIt := func(key string) int {
		r := httptest.NewRequest("PUT", "/mine/copy", nil)
		r.Header.Set("x-amz-copy-source", "/shared/a")
		r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/20261227/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=0")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		return rec.Code
	}
	asKey(t, s, "nimbus", "s3", "PUT", "/mine", "")
	for _, key := range []string{"wide", "nimbus"} {
		if rec := asKey(t, s, key, "s3", "PUT", "/shared", ""); rec.Code != 409 {
			t.Errorf("%s makes a bucket whose name is taken: %d %s", key, rec.Code, rec.Body)
		}
	}
	for _, key := range []string{"wide", "nimbus"} { // a role that may do anything, and the root
		policy(dev, "")
		if got := copyIt(key); got != 403 {
			t.Error(key, got)
		}
		policy(DefaultAccountID, "")
		if got := copyIt(key); got != 200 {
			t.Error(key, got)
		}
	}
	if _, body := get("nimbus", "/mine/copy"); body != "bytes" {
		t.Error(body)
	}
}

func TestAQueueAndAFunctionOfAnotherAccount(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	iamForms(t, s, "nimbus", aRole("app", "*"), mayDo("app", "sqs:*", "*"), mayDo("app", "lambda:*", "*"))
	rec, doc := sqsCall(t, s, dev, "CreateQueue", `{"QueueName":"orders"}`)
	if rec.Code != 200 || !strings.Contains(str(doc["QueueUrl"]), "/"+dev+"/orders") {
		t.Fatal(rec.Code, rec.Body)
	}
	send := `{"QueueUrl":"` + str(doc["QueueUrl"]) + `","MessageBody":"hello"}`
	if rec, _ := sqsCall(t, s, "app", "SendMessage", send); rec.Code != 403 {
		t.Error(rec.Code, rec.Body)
	}
	policy, _ := json.Marshal(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"000000000000"},"Action":"sqs:*","Resource":"arn:aws:sqs:us-east-1:` + dev + `:orders"}]}`)
	if rec, _ := sqsCall(t, s, dev, "SetQueueAttributes", `{"QueueUrl":"`+str(doc["QueueUrl"])+`","Attributes":{"Policy":`+string(policy)+`}}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec, _ := sqsCall(t, s, "app", "SendMessage", send); rec.Code != 200 {
		t.Error(rec.Code, rec.Body)
	}
	if rec, doc := sqsCall(t, s, "app", "GetQueueUrl", `{"QueueName":"orders","QueueOwnerAWSAccountId":"`+dev+`"}`); rec.Code != 200 || !strings.Contains(str(doc["QueueUrl"]), dev) {
		t.Error(rec.Code, rec.Body)
	}
	if rec, _ := sqsCall(t, s, "app", "GetQueueUrl", `{"QueueName":"orders"}`); rec.Code == 200 {
		t.Error("a queue of another account by its name alone")
	}

	// A function is named by its ARN, and then its own policy is asked.
	m := s.account(dev)
	fn := &lambdaFunction{FunctionName: "f", FunctionArn: m.lambdaARN("f")}
	if aerr := m.saveFunction(fn); aerr != nil {
		t.Fatal(aerr)
	}
	path := "/2015-03-31/functions/" + url.PathEscape(fn.FunctionArn) + "/configuration"
	if rec := asKey(t, s, "app", "lambda", "GET", path, ""); rec.Code != 403 || !strings.Contains(rec.Body.String(), "belongs to account "+dev) {
		t.Error(rec.Code, rec.Body)
	}
	fn.NimbusPolicy = map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{"Effect": "Allow",
		"Principal": map[string]any{"AWS": DefaultAccountID}, "Action": "lambda:*", "Resource": fn.FunctionArn}}}
	_ = m.saveFunction(fn)
	if rec := asKey(t, s, "app", "lambda", "GET", path, ""); rec.Code != 200 {
		t.Error(rec.Code, rec.Body)
	}
}

func TestARoleOfAnotherAccount(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev, ops := newMember(t, s, "dev"), newMember(t, s, "ops")
	target := "arn:aws:iam::" + dev + ":role/deploy"
	iamForms(t, s, "nimbus", aRole("a", "*"), mayDo("a", "sts:AssumeRole", target), aRole("b", "*"))
	iamForms(t, s, dev, aRole("deploy", ops))
	may := func(key string) int {
		code, _ := signedAs(t, s, "sts", key, "", "Action=AssumeRole&RoleSessionName=test&RoleArn="+url.QueryEscape(target))
		return code
	}
	if may("a") != 403 || may("nimbus") != 403 || may(ops) != 200 {
		t.Error("trusted to ops alone:", may("a"), may("nimbus"), may(ops))
	}
	iamForms(t, s, dev, "Action=UpdateAssumeRolePolicy&RoleName=deploy&"+strings.Replace(strings.SplitN(aRole("x", DefaultAccountID), "&", 3)[2], "AssumeRolePolicyDocument", "PolicyDocument", 1))
	if may("a") != 200 || may("b") != 403 || may("nimbus") != 200 || may(ops) != 403 {
		t.Error("trusted to the first account:", may("a"), may("b"), may("nimbus"), may(ops))
	}
	if code, body := signedAs(t, s, "sts", "nimbus", "", "Action=AssumeRole&RoleSessionName=test&RoleArn=arn:aws:iam::"+dev+":role/none"); code != 403 {
		t.Error("a role that is not there:", code, body)
	}
}

func TestServiceControlPolicies(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	root := s.orgRoot().ID
	iamForms(t, s, dev, aRole("app", "*"), mayDo("app", "*", "*"))
	vpc := func(key string) (int, string) {
		return signedAs(t, s, "ec2", key, "", "Action=CreateVpc&CidrBlock=10.0.0.0/16")
	}
	can := func(when string, want map[string]bool) {
		t.Helper()
		for key, yes := range want {
			if code, body := vpc(key); (code == 200) != yes {
				t.Errorf("%s, %s: %d %s", when, key, code, body)
			}
		}
	}
	all, none := map[string]bool{dev: true, "app": true, "nimbus": true}, map[string]bool{dev: false, "app": false, "nimbus": true}
	policy := func(name, doc string) string {
		body, _ := json.Marshal(map[string]any{"Name": name, "Type": scpType, "Content": doc, "Description": ""})
		return str(objMap(objMap(mustOrg(t, s, "CreatePolicy", string(body))["Policy"])["PolicySummary"])["Id"])
	}
	deny := policy("no networks", `{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Action":"ec2:CreateVpc","Resource":"*"}]}`)
	attach := func(action, id, target string) {
		t.Helper()
		mustOrg(t, s, action, `{"PolicyId":"`+id+`","TargetId":"`+target+`"}`)
	}
	orgFails(t, s, "AttachPolicy", `{"PolicyId":"`+deny+`","TargetId":"`+dev+`"}`, "PolicyTypeNotEnabledException")
	mustOrg(t, s, "EnablePolicyType", `{"RootId":"`+root+`","PolicyType":"SERVICE_CONTROL_POLICY"}`)
	can("nothing but FullAWSAccess", all)

	unit := str(objMap(mustOrg(t, s, "CreateOrganizationalUnit", `{"ParentId":"`+root+`","Name":"work"}`)["OrganizationalUnit"])["Id"])
	mustOrg(t, s, "MoveAccount", `{"AccountId":"`+dev+`","SourceParentId":"`+root+`","DestinationParentId":"`+unit+`"}`)
	for _, at := range []string{dev, unit, root} {
		attach("AttachPolicy", deny, at)
		can("denied on "+at, none)
		if _, body := vpc(dev); !strings.Contains(body, "no networks") || !strings.Contains(body, at) {
			t.Error("the refusal does not say what refused:", body)
		}
		attach("DetachPolicy", deny, at)
		can("no longer denied on "+at, all)
	}

	// Each level must allow, and only what every one allows is allowed.
	few := policy("only s3", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}`)
	attach("AttachPolicy", few, unit)
	can("one that allows less beside one that allows everything", all)
	attach("DetachPolicy", fullAccessID, unit)
	can("one that allows less", none)
	if code := asKey(t, s, "app", "s3", "PUT", "/fine", "").Code; code != 200 {
		t.Error("what it does allow:", code)
	}
	orgFails(t, s, "DetachPolicy", `{"PolicyId":"`+few+`","TargetId":"`+unit+`"}`, "ConstraintViolationException")
	// A bucket policy that names the caller steps over a boundary, and not over this.
	key, token := assumeIn(t, s, "nimbus", "", "arn:aws:iam::"+dev+":role/OrganizationAccountAccessRole")
	if code, _ := signedAs(t, s, "ec2", key, token, "Action=DescribeVpcs"); code != 403 {
		t.Error("the role the management account comes in by is held back too:", code)
	}
	if c := s.ExplainOne("app", "ec2:CreateVpc", "arn:aws:ec2:us-east-1:"+dev+":vpc/*"); c.Allowed {
		t.Error("nimbus can says otherwise")
	}

	mustOrg(t, s, "DisablePolicyType", `{"RootId":"`+root+`","PolicyType":"SERVICE_CONTROL_POLICY"}`)
	can("switched off", all)
	if p := s.orgPolicy(few); len(p.Targets) != 0 {
		t.Error("switching off detaches", p.Targets)
	}
}

func TestOrganizationKeysInAPolicy(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	org, root := s.organization().ID, s.orgRoot().ID
	iamForms(t, s, "nimbus", aRole("reader", "*"), mayDo("reader", "s3:*", "*"))
	asKey(t, s, dev, "s3", "PUT", "/b", "")
	asKey(t, s, dev, "s3", "PUT", "/b/k", "x")
	for cond, want := range map[string]int{
		`{"StringEquals":{"aws:PrincipalOrgID":"` + org + `"}}`:                                        200,
		`{"StringEquals":{"aws:PrincipalOrgID":"o-other"}}`:                                            403,
		`{"StringEquals":{"aws:PrincipalAccount":"000000000000","aws:ResourceAccount":"` + dev + `"}}`: 200,
		`{"StringEquals":{"aws:PrincipalAccount":"` + dev + `"}}`:                                      403,
		`{"StringEquals":{"aws:ResourceOrgID":"` + org + `"}}`:                                         200,
		`{"ForAnyValue:StringLike":{"aws:PrincipalOrgPaths":"` + org + "/" + root + `/*"}}`:            200,
		`{"ForAnyValue:StringLike":{"aws:PrincipalOrgPaths":"` + org + `/r-else/*"}}`:                  403,
		`{"StringLike":{"aws:PrincipalOrgPaths":"*"}}`:                                                 403, // it is a set
	} {
		doc := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*","Condition":` + cond + `}]}`
		if rec := asKey(t, s, dev, "s3", "PUT", "/b?policy", doc); rec.Code >= 300 {
			t.Fatal(rec.Body)
		}
		if got := asKey(t, s, "reader", "s3", "GET", "/b/k", "").Code; got != want {
			t.Errorf("%s: %d, want %d", cond, got, want)
		}
	}
	// Nobody is of no account.
	doc := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*","Condition":{"StringEquals":{"aws:PrincipalOrgID":"` + org + `"}}}]}`
	asKey(t, s, dev, "s3", "PUT", "/b?policy", doc)
	unsigned := httptest.NewRecorder()
	s.ServeHTTP(unsigned, httptest.NewRequest("GET", "/b/k", nil))
	if unsigned.Code != 403 {
		t.Error("an unsigned request is of an organization")
	}
}

func TestOrganizationsCalls(t *testing.T) {
	s := newTestServer(t)
	orgFails(t, s, "DescribeOrganization", `{}`, "AWSOrganizationsNotInUseException")
	dev := newMember(t, s, "dev")
	orgFails(t, s, "CreateOrganization", `{}`, "AlreadyInOrganizationException")
	root := s.orgRoot().ID
	if again := objMap(mustOrg(t, s, "CreateAccount", `{"AccountName":"x","Email":"DEV@example.com"}`)["CreateAccountStatus"]); again["State"] != "FAILED" || again["FailureReason"] != "EMAIL_ALREADY_EXISTS" {
		t.Error(again)
	} else if got := objMap(mustOrg(t, s, "DescribeCreateAccountStatus", `{"CreateAccountRequestId":"`+str(again["Id"])+`"}`)["CreateAccountStatus"]); got["State"] != "FAILED" {
		t.Error(got)
	}
	for _, email := range []string{"", "a@b", "a b@c.de", "a@@c.de", "x@.de"} {
		orgFails(t, s, "CreateAccount", `{"AccountName":"x","Email":"`+email+`"}`, "InvalidInputException")
	}
	if n := len(objList(mustOrg(t, s, "ListAccounts", `{}`)["Accounts"])); n != 2 {
		t.Error(n, "accounts")
	}
	first := mustOrg(t, s, "ListAccounts", `{"MaxResults":1}`)
	if next := mustOrg(t, s, "ListAccounts", `{"MaxResults":1,"NextToken":"`+str(first["NextToken"])+`"}`); len(objList(next["Accounts"])) != 1 || next["NextToken"] != nil {
		t.Error(next)
	}
	a := objMap(mustOrg(t, s, "DescribeAccount", `{"AccountId":"`+dev+`"}`)["Account"])
	if a["Name"] != "dev" || a["Status"] != "ACTIVE" || a["nimbusParent"] != nil {
		t.Error(a)
	}
	parent := root
	for i := range maxUnitDepth {
		parent = str(objMap(mustOrg(t, s, "CreateOrganizationalUnit", fmt.Sprintf(`{"ParentId":%q,"Name":"u%d"}`, parent, i))["OrganizationalUnit"])["Id"])
	}
	orgFails(t, s, "CreateOrganizationalUnit", `{"ParentId":"`+parent+`","Name":"deep"}`, "ConstraintViolationException")
	orgFails(t, s, "CreateOrganizationalUnit", `{"ParentId":"`+root+`","Name":"u0"}`, "DuplicateOrganizationalUnitException")
	mustOrg(t, s, "MoveAccount", `{"AccountId":"`+dev+`","SourceParentId":"`+root+`","DestinationParentId":"`+parent+`"}`)
	orgFails(t, s, "MoveAccount", `{"AccountId":"`+dev+`","SourceParentId":"`+root+`","DestinationParentId":"`+parent+`"}`, "SourceParentNotFoundException")
	orgFails(t, s, "DeleteOrganizationalUnit", `{"OrganizationalUnitId":"`+parent+`"}`, "OrganizationalUnitNotEmptyException")
	if got := objList(mustOrg(t, s, "ListParents", `{"ChildId":"`+dev+`"}`)["Parents"]); str(got[0]["Id"]) != parent || str(got[0]["Type"]) != "ORGANIZATIONAL_UNIT" {
		t.Error(got)
	}
	if _, path := s.orgPath(dev); strings.Count(path, "/ou-") != maxUnitDepth || !strings.HasSuffix(path, parent+"/") {
		t.Error(path)
	}
	mustOrg(t, s, "TagResource", `{"ResourceId":"`+dev+`","Tags":[{"Key":"team","Value":"a"},{"Key":"env","Value":"x"}]}`)
	mustOrg(t, s, "UntagResource", `{"ResourceId":"`+dev+`","TagKeys":["env"]}`)
	if got := fmt.Sprint(mustOrg(t, s, "ListTagsForResource", `{"ResourceId":"`+dev+`"}`)["Tags"]); got != "[map[Key:team Value:a]]" {
		t.Error(got)
	}
	mustOrg(t, s, "EnableAWSServiceAccess", `{"ServicePrincipal":"sso.amazonaws.com"}`)
	if got := objList(mustOrg(t, s, "ListAWSServiceAccessForOrganization", `{}`)["EnabledServicePrincipals"]); len(got) != 1 {
		t.Error(got)
	}
	for _, body := range []string{`{"Name":"a","Type":"RESOURCE_CONTROL_POLICY","Content":"{}"}`, `{"Name":"a","Type":"TAG_POLICY","Content":"{}"}`} {
		orgFails(t, s, "CreatePolicy", body, "PolicyTypeNotAvailableForOrganizationException")
	}
	orgFails(t, s, "CreatePolicy", `{"Name":"a","Type":"SERVICE_CONTROL_POLICY","Content":"{\"Statement\":[{\"Effect\":\"Allow\"}]}"}`, "MalformedPolicyDocumentException")
	orgFails(t, s, "DeletePolicy", `{"PolicyId":"p-FullAWSAccess"}`, "InvalidInputException")
	orgFails(t, s, "InviteAccountToOrganization", `{}`, "InvalidAction")

	// A member asks which organization it is in, and changes nothing.
	if code, doc := orgCall(t, s, dev, "DescribeOrganization", `{}`); code != 200 || str(objMap(doc["Organization"])["Id"]) != s.organization().ID {
		t.Error(code, doc)
	}
	if code, doc := orgCall(t, s, dev, "ListAccounts", `{}`); code != 400 || doc["__type"] != "AccessDeniedException" {
		t.Error(code, doc)
	}

	orgFails(t, s, "CloseAccount", `{"AccountId":"000000000000"}`, "ConstraintViolationException")
	_ = s.account(dev).saveFunction(&lambdaFunction{FunctionName: "f", FunctionArn: s.account(dev).lambdaARN("f")})
	mustOrg(t, s, "CloseAccount", `{"AccountId":"`+dev+`"}`)
	for end := time.Now().Add(5 * time.Second); s.store.All().Exists(s.account(dev).lambdaARN("f")); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("what a closed account ran is still there")
		}
	}
	if code, body := signedAs(t, s, "sts", dev, "", "Action=GetCallerIdentity"); code != 403 || !strings.Contains(body, "is closed") {
		t.Error(code, body)
	}
	orgFails(t, s, "CloseAccount", `{"AccountId":"`+dev+`"}`, "AccountAlreadyClosedException")
	if newMember(t, s, "dev") == dev {
		t.Error("the address of a closed account is free, and its id is not")
	}
	orgFails(t, s, "DeleteOrganization", `{}`, "OrganizationNotEmptyException")

	// A closed account holds up neither the unit it was in nor the rest.
	for _, a := range list[orgAccount](s, typeOrgAccount) {
		if a.Status == "ACTIVE" && a.ID != DefaultAccountID {
			mustOrg(t, s, "CloseAccount", `{"AccountId":"`+a.ID+`"}`)
		}
	}
	for at := parent; at != root; {
		up := s.orgNode(at).Parent
		mustOrg(t, s, "DeleteOrganizationalUnit", `{"OrganizationalUnitId":"`+at+`"}`)
		at = up
	}
	if a := s.orgAccount(dev); a == nil || a.Parent != root {
		t.Error("a closed account went with its unit", a)
	}
	mustOrg(t, s, "DeleteOrganization", `{}`)
	if code, _ := signedAs(t, s, "sts", dev, "", "Action=GetCallerIdentity"); code != 403 {
		t.Error("deleting the organization opened a closed account again")
	}
}

func TestAccountsSurviveARestartAndNotAReset(t *testing.T) {
	dir := t.TempDir()
	open := func() (*Server, *core.Store) {
		bus := core.NewBus(100)
		store, err := core.NewStore(bus, dir)
		if err != nil {
			t.Fatal(err)
		}
		s := New(Config{PublicURL: "http://localhost:4702", TLSURL: "https://localhost:4704", DataDir: dir, EnforceIAM: true}, store, bus)
		f := docker.NewFakeFor(t)
		f.Unavailable = true
		s.UseDocker(f)
		return s, store
	}
	s, _ := open()
	dev := newMember(t, s, "dev")
	asKey(t, s, dev, "s3", "PUT", "/theirs", "")
	asKey(t, s, dev, "s3", "PUT", "/theirs/k", "bytes")
	s.Shutdown(context.Background())

	s, store := open()
	if rec := asKey(t, s, dev, "s3", "GET", "/theirs/k", ""); rec.Code != 200 || rec.Body.String() != "bytes" {
		t.Error(rec.Code, rec.Body)
	}
	if rec := asKey(t, s, "nimbus", "s3", "GET", "/theirs/k", ""); rec.Code != 403 {
		t.Error("whose it is was forgotten", rec.Code)
	}
	m := s.account(dev)
	if got := m.IssuerURL("c"); !strings.HasPrefix(got, "https://localhost:4704/_nimbus/account/"+dev+"/oidc/") || !s.servesIssuer(got) {
		t.Error(got)
	}
	if !strings.HasSuffix(m.webhookEndpoint, "/_nimbus/account/"+dev) || strings.Contains(s.webhookEndpoint, "account") {
		t.Error(m.webhookEndpoint, s.webhookEndpoint)
	}

	store.Reset()
	if s.account(dev) != nil || s.organization() != nil {
		t.Error("a reset leaves an account")
	}
	left := store.List(nil)
	if len(left) != 1 || left[0].Type != typeAccount {
		t.Error(len(left), "left")
	}
	if newMember(t, s, "again"); len(s.every()) != 2 {
		t.Error(len(s.every()))
	}
}

// Nimbus's own paths in another account have a prefix, and only those.
func TestTheAccountPrefix(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	for path, want := range map[string]*Server{
		accountPrefix + dev + "/oidc/x/keys":             s.account(dev),
		accountPrefix + dev + "/_nimbus/eks/c/authorize": s.account(dev),
		accountPrefix + dev + "/bucket":                  s,
		accountPrefix + "123456789012/oidc/x":            s,
		"/oidc/x/keys":                                   s,
	} {
		if got, _ := s.front(httptest.NewRequest("GET", path, nil)); got != want {
			t.Errorf("%s goes to %s", path, got.cfg.AccountID)
		}
	}
}

// A cluster is asked who a token is, and a key of another account must not be
// taken for the root of the cluster's.
func TestAnotherAccountsKeyInACluster(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	iamForms(t, s, "nimbus", aRole("mine", "*"))
	m := s.account(dev)
	for key, want := range map[string]string{"mine": "arn:aws:iam::000000000000:role/mine", "nimbus": "arn:aws:iam::000000000000:root", dev: "arn:aws:iam::" + dev + ":root"} {
		if got := m.principalForKey(key, ""); got != want {
			t.Errorf("%s is %s", key, got)
		}
	}
}

// An organization's policy holds back a member's role in another account too,
// and a bucket policy that names a user does not step over it.
func TestAnOrganizationsPolicyIsNotSteppedOver(t *testing.T) {
	s := newEnforcingServer(t, "")
	dev := newMember(t, s, "dev")
	iamAs := func(key, form string) { iamForms(t, s, key, form) }
	iamAs(dev, aRole("app", dev))
	iamAs(dev, mayDo("app", "*", "*"))
	iamAs(dev, "Action=CreateUser&UserName=ann")
	key, token := assumeIn(t, s, dev, "", "arn:aws:iam::"+dev+":role/app")
	for _, b := range []struct{ owner, name, who string }{{"nimbus", "ours", "arn:aws:iam::" + dev + ":role/app"}, {dev, "theirs", "arn:aws:iam::" + dev + ":user/ann"}} {
		asKey(t, s, b.owner, "s3", "PUT", "/"+b.name, "")
		asKey(t, s, b.owner, "s3", "PUT", "/"+b.name+"/k", "x")
		if rec := asKey(t, s, b.owner, "s3", "PUT", "/"+b.name+"?policy", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"`+b.who+`"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::`+b.name+`/*"}]}`); rec.Code >= 300 {
			t.Fatal(rec.Body)
		}
	}
	session := func() int {
		r := httptest.NewRequest("GET", "/ours/k", nil)
		r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/20261227/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=0")
		r.Header.Set("X-Amz-Security-Token", token)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		return rec.Code
	}
	user := func() int { return asKey(t, s, "ann", "s3", "GET", "/theirs/k", "").Code }
	if session() != 200 || user() != 200 {
		t.Fatal("before:", session(), user())
	}
	mustOrg(t, s, "EnablePolicyType", `{"RootId":"`+s.orgRoot().ID+`","PolicyType":"SERVICE_CONTROL_POLICY"}`)
	out := mustOrg(t, s, "CreatePolicy", `{"Name":"ec2","Type":"SERVICE_CONTROL_POLICY","Description":"","Content":"{\"Version\":\"2012-10-17\",\"Statement\":[{\"Effect\":\"Allow\",\"Action\":\"ec2:*\",\"Resource\":\"*\"}]}"}`)
	id := str(objMap(objMap(out["Policy"])["PolicySummary"])["Id"])
	mustOrg(t, s, "AttachPolicy", `{"PolicyId":"`+id+`","TargetId":"`+dev+`"}`)
	mustOrg(t, s, "DetachPolicy", `{"PolicyId":"p-FullAWSAccess","TargetId":"`+dev+`"}`)
	if session() != 403 || user() != 403 {
		t.Error("after:", session(), user())
	}
	// One account checks the tokens another hands out.
	if a, b := s.sessionSecret(), s.account(dev).sessionSecret(); string(a) != string(b) {
		t.Error("two secrets")
	}
}

func TestAnUnsignedRequestIsOfNoAccount(t *testing.T) {
	s := newEnforcingServer(t, "")
	c := anonymousS3Caller()
	ctx := s.conditionContext(standInRequest(), c.Principal)
	s.withAccounts(c, "arn:aws:s3:::b", ctx)
	if got, there := lookupKey(ctx, "aws:principalaccount"); there {
		t.Error(got)
	}
	if got, _ := lookupKey(ctx, "aws:resourceaccount"); got != DefaultAccountID {
		t.Error(got)
	}
}

// Nothing of IAM's is inside something else, whatever its path looks like.
func TestAPathThatReadsLikeAnotherUser(t *testing.T) {
	s := newEnforcingServer(t, "")
	iamForms(t, s, "nimbus", "Action=CreateUser&UserName=Alice", "Action=CreateGroup&GroupName=Admins")
	if got := s.storedARN("arn:aws:iam::000000000000:user/ALICE/bob"); got != "arn:aws:iam::000000000000:user/ALICE/bob" {
		t.Error(got)
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader("Action=UpdateGroup&GroupName=ADMINS&NewPath=/x/"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got, _ := s.iamTarget(r); len(got.Others) != 1 || got.Others[0] != "arn:aws:iam::000000000000:group/x/Admins" {
		t.Error(got.Others)
	}
}

// What nobody signs, and what reads another account without going through its
// front door, end with an account that is closed.
func TestNothingOfAClosedAccountAnswers(t *testing.T) {
	s := newTestServer(t) // with no IAM enforced, so only the closing can refuse
	dev := newMember(t, s, "dev")
	m := s.account(dev)
	do := func(key, method, target, host, body string, headers ...string) (int, string) {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		if host != "" {
			r.Host = host
		}
		if key != "" {
			r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/20261110/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=2c")
		}
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	for _, at := range [][3]string{{dev, "/theirs"}, {dev, "/theirs/index.html", "hello"}, {"nimbus", "/ours"}} {
		if code, body := do(at[0], "PUT", at[1], "", at[2]); code != 200 {
			t.Fatal(at, code, body)
		}
	}
	if code, body := do(dev, "PUT", "/theirs?website", "", `<WebsiteConfiguration><IndexDocument><Suffix>index.html</Suffix></IndexDocument></WebsiteConfiguration>`); code != 200 {
		t.Fatal(code, body)
	}
	c := &eksCluster{Name: "k", Arn: "arn:aws:eks:us-east-1:000000000000:cluster/k", Status: "ACTIVE"}
	if aerr := s.saveEKSCluster(c); aerr != nil {
		t.Fatal(aerr)
	}
	refusals := func() []string {
		var out []string
		_, site := do("", "GET", "/", "theirs"+websiteLabel+".nimbus.localhost", "")
		_, issuer := do("", "GET", accountPrefix+dev+oidcPrefix+"x/.well-known/openid-configuration", "", "")
		_, fn := do("", "GET", accountPrefix+dev+lambdaURLPrefix+"abc/", "", "")
		_, copied := do("nimbus", "PUT", "/ours/copy", "", "", "x-amz-copy-source", "/theirs/index.html")
		_, review := s.reviewEKSToken(t.Context(), "k", eksToken(dev, time.Now()))
		for _, answer := range []string{site, issuer, fn, copied, review} {
			if !strings.Contains(answer, "account "+dev+" is closed") {
				out = append(out, answer)
			}
		}
		return out
	}
	if open := refusals(); len(open) != 5 {
		t.Fatal("refused before it was closed:", open)
	}
	mustOrg(t, s, "CloseAccount", `{"AccountId":"`+dev+`"}`)
	if !m.closed() {
		t.Fatal("not closed")
	}
	if open := refusals(); len(open) != 0 {
		t.Error("still answered:", open)
	}
}
