package aws

import (
	"encoding/base32"
	"encoding/base64"
	"encoding/xml"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// RFC 6238, appendix B: the eight digit values of its table end in these six.
func TestTheCodesAreRFC6238s(t *testing.T) {
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		if got := totp([]byte("12345678901234567890"), at/totpStep); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
	}
}

// signedAs sends a Query request with a key and, when given, a session token.
func signedAs(t *testing.T, s *Server, service, key, token, form string) (int, string) {
	t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/20261110/us-east-1/"+service+"/aws4_request, SignedHeaders=host, Signature=2c")
	if token != "" {
		r.Header.Set("X-Amz-Security-Token", token)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func inXML(body, name string) string {
	_, rest, _ := strings.Cut(body, "<"+name+">")
	v, _, _ := strings.Cut(rest, "</"+name+">")
	return v
}

// device makes alice, her access key and an enabled device, and hands back the
// key, the serial number and the seed.
func device(t *testing.T, s *Server, policy string) (key, serial string, seed []byte) {
	t.Helper()
	must := func(form string) string {
		t.Helper()
		code, body := signedAs(t, s, "iam", "nimbus", "", form)
		if code != 200 {
			t.Fatalf("%s: %d %s", form, code, body)
		}
		return body
	}
	must("Action=CreateUser&UserName=alice")
	must("Action=PutUserPolicy&UserName=alice&PolicyName=p&PolicyDocument=" + url.QueryEscape(policy))
	key = inXML(must("Action=CreateAccessKey&UserName=alice"), "AccessKeyId")
	body := must("Action=CreateVirtualMFADevice&VirtualMFADeviceName=phone")
	serial = inXML(body, "SerialNumber")
	text, err := base64.StdEncoding.DecodeString(inXML(body, "Base32StringSeed"))
	if err != nil {
		t.Fatal(err)
	}
	if seed, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(string(text)); err != nil {
		t.Fatal(err)
	}
	step := time.Now().Unix()/totpStep - 10 // so that the codes of now are still to come
	must("Action=EnableMFADevice&UserName=alice&SerialNumber=" + serial + "&AuthenticationCode1=" + totp(seed, step) + "&AuthenticationCode2=" + totp(seed, step+1))
	_ = updateTyped(s, serial, func(d *mfaDevice) { d.Drift = 0 })
	return key, serial, seed
}

const needsMFA = `{"Version":"2012-10-17","Statement":[
	{"Effect":"Allow","Action":["iam:*","sts:*"],"Resource":"*"},
	{"Effect":"Allow","Action":"s3:ListAllMyBuckets","Resource":"*","Condition":{"Bool":{"aws:MultiFactorAuthPresent":"true"},"NumericLessThan":{"aws:MultiFactorAuthAge":"600"}}}]}`

func TestAnMFACodeBuysASessionThatSaysSo(t *testing.T) {
	s := newEnforcingServer(t, "")
	key, serial, seed := device(t, s, needsMFA)
	buckets := func(key, token string) int {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/20261203/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=x")
		if token != "" {
			r.Header.Set("X-Amz-Security-Token", token)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := buckets(key, ""); code != 403 {
		t.Errorf("without MFA: %d", code)
	}
	session := func(extra string) (int, string, string) {
		code, body := signedAs(t, s, "sts", key, "", "Action=GetSessionToken"+extra)
		return code, inXML(body, "AccessKeyId"), inXML(body, "SessionToken")
	}
	code, id, token := session("")
	if code != 200 || buckets(id, token) != 403 {
		t.Errorf("a session without MFA: %d, and %d", code, buckets(id, token))
	}
	if code, body := signedAs(t, s, "iam", id, token, "Action=ListUsers"); code != 403 {
		t.Errorf("a session without MFA calls IAM: %d %s", code, body)
	}
	if code, body := signedAs(t, s, "sts", id, token, "Action=GetCallerIdentity"); code != 200 || !strings.Contains(body, ":user/alice") {
		t.Errorf("%d %s", code, body)
	}
	if code, _ := signedAs(t, s, "sts", id, token, "Action=GetSessionToken"); code != 403 {
		t.Errorf("a session of a session: %d", code)
	}
	now := totp(seed, time.Now().Unix()/totpStep)
	proof := "&SerialNumber=" + serial + "&TokenCode="
	if code, _, _ := session(proof + "000000"); code != 403 && now != "000000" {
		t.Errorf("a wrong code: %d", code)
	}
	code, id, token = session(proof + now)
	if code != 200 || buckets(id, token) != 200 {
		t.Fatalf("with MFA: %d, and %d", code, buckets(id, token))
	}
	if code, body := signedAs(t, s, "iam", id, token, "Action=ListUsers"); code != 200 {
		t.Errorf("with MFA IAM answers %d %s", code, body)
	}
	if code, _, _ := session(proof + now); code != 403 {
		t.Errorf("a code used twice: %d", code)
	}
	// The key alone is nobody's, and neither is the token beside another key.
	if buckets(id, "") != 403 || buckets(key, token) != 403 {
		t.Error("half of a session is worth something")
	}
	if c, ok := s.callerForCredential(id, s.sessionTokenWith(sessionFacts{User: s.iamARN("user", "/", "alice"), MFA: 1}, "session", time.Now().Add(time.Hour))); ok && c.mfaAt != 0 {
		t.Error("one session's key goes with another's token")
	}
	old := sessionFacts{User: s.iamARN("user", "/", "alice"), MFA: time.Now().Unix() - 700}
	if code := buckets(sessionKeyForFacts(old), s.sessionTokenWith(old, "session", time.Now().Add(time.Hour))); code != 403 {
		t.Errorf("MFA of eleven minutes ago: %d", code)
	}
}

func TestARoleThatAsksForMFA(t *testing.T) {
	s := newEnforcingServer(t, "")
	key, serial, seed := device(t, s, needsMFA)
	trust := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::000000000000:user/alice"},
		"Action":"sts:AssumeRole","Condition":{"Bool":{"aws:MultiFactorAuthPresent":"true"}}}]}`
	for _, form := range []url.Values{
		{"Action": {"CreateRole"}, "RoleName": {"ops"}, "AssumeRolePolicyDocument": {trust}},
		{"Action": {"PutRolePolicy"}, "RoleName": {"ops"}, "PolicyName": {"p"}, "PolicyDocument": {needsMFA}},
	} {
		if code, body := signedAs(t, s, "iam", "nimbus", "", form.Encode()); code != 200 {
			t.Fatalf("%d %s", code, body)
		}
	}
	assume := "Action=AssumeRole&RoleSessionName=me&RoleArn=arn:aws:iam::000000000000:role/ops"
	if code, body := signedAs(t, s, "sts", key, "", assume); code != 403 {
		t.Errorf("without MFA: %d %s", code, body)
	}
	proof := "&SerialNumber=" + serial + "&TokenCode=" + totp(seed, time.Now().Unix()/totpStep)
	if code, _ := signedAs(t, s, "sts", "ops", "", assume+proof); code != 403 {
		t.Errorf("somebody else's device: %d", code)
	}
	code, body := signedAs(t, s, "sts", key, "", assume+proof)
	if code != 200 {
		t.Fatalf("with MFA: %d %s", code, body)
	}
	c, _ := s.callerForCredential(inXML(body, "AccessKeyId"), inXML(body, "SessionToken"))
	if c.Principal.Name != "ops" || c.mfaAt == 0 {
		t.Errorf("%+v", c)
	}
	if d := s.decide(c, "s3:ListAllMyBuckets", "*", s.explainContext(c.Principal)); !d.Allowed {
		t.Errorf("the role's session does not say MFA: %s", d.Reason)
	}
}

// BoolIfExists is the way AWS recommends to ask, and Bool the trap: a request
// with a long-term key has no such key at all.
func TestALongTermKeyHasNoMFAKeyAtAll(t *testing.T) {
	s := newEnforcingServer(t, "")
	device(t, s, needsMFA)
	c, _ := s.callerForKey("alice")
	role := caller{temporary: true}
	for _, x := range []struct {
		c    caller
		want string
	}{{c, "-"}, {role, "false"}, {caller{temporary: true, mfaAt: time.Now().Unix()}, "true"}} {
		got, ok := lookupKey(s.withTags(x.c, "*", nil), "aws:MultiFactorAuthPresent")
		if !ok {
			got = "-"
		}
		if got != x.want {
			t.Errorf("%+v: %s, want %s", x.c.Principal, got, x.want)
		}
	}
}

func TestAnAccessKeyIsItsUserUntilItGoes(t *testing.T) {
	s := newEnforcingServer(t, "")
	key, serial, _ := device(t, s, `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["iam:*AccessKey*","iam:GetUser"],"Resource":"arn:aws:iam::*:user/${aws:username}"}]}`)
	who := func() (int, string) { return signedAs(t, s, "sts", key, "", "Action=GetCallerIdentity") }
	if code, body := who(); code != 200 || !strings.Contains(body, ":user/alice") {
		t.Fatalf("%d %s", code, body)
	}
	// Named or not, a user is herself.
	code, body := signedAs(t, s, "iam", key, "", "Action=CreateAccessKey")
	second := inXML(body, "AccessKeyId")
	if code != 200 || inXML(body, "UserName") != "alice" || len(inXML(body, "SecretAccessKey")) != 40 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := signedAs(t, s, "iam", key, "", "Action=GetUser"); code != 200 || inXML(body, "UserName") != "alice" {
		t.Errorf("%d %s", code, body)
	}
	if code, body := signedAs(t, s, "iam", key, "", "Action=CreateAccessKey"); code != 409 || !strings.Contains(body, "LimitExceeded") {
		t.Errorf("a third key: %d %s", code, body)
	}
	if code, _ := signedAs(t, s, "iam", key, "", "Action=ListAccessKeys&UserName=bob"); code != 403 {
		t.Errorf("another user's keys: %d", code)
	}
	if _, body := signedAs(t, s, "iam", key, "", "Action=ListAccessKeys"); strings.Contains(body, "Secret") || strings.Count(body, "<member>") != 2 {
		t.Errorf("%s", body)
	}
	for _, change := range []string{"Action=UpdateAccessKey&Status=Inactive&UserName=alice&AccessKeyId=" + key, "Action=DeleteAccessKey&UserName=alice&AccessKeyId=" + key} {
		if code, body := signedAs(t, s, "iam", "nimbus", "", change); code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		if code, body := who(); code != 403 || !strings.Contains(body, "InvalidClientTokenId") {
			t.Errorf("after %s: %d %s", change, code, body)
		}
	}
	// She cannot go while she has a key, a device or a policy.
	for _, step := range []struct{ says, undo string }{
		{"access keys", "Action=DeleteAccessKey&UserName=alice&AccessKeyId=" + second},
		{"MFA device", "Action=DeactivateMFADevice&UserName=alice&SerialNumber=" + serial},
		{"delete policies", "Action=DeleteUserPolicy&UserName=alice&PolicyName=p"},
	} {
		if code, body := signedAs(t, s, "iam", "nimbus", "", "Action=DeleteUser&UserName=alice"); code != 409 || !strings.Contains(body, step.says) {
			t.Errorf("%d %s, want %s", code, body, step.says)
		}
		if code, body := signedAs(t, s, "iam", "nimbus", "", step.undo); code != 200 {
			t.Fatalf("%d %s", code, body)
		}
	}
	if code, body := signedAs(t, s, "iam", "nimbus", "", "Action=DeleteUser&UserName=alice"); code != 200 {
		t.Errorf("%d %s", code, body)
	}
}

func TestADevicesLife(t *testing.T) {
	s, _ := newLambdaTestServer(t)
	_, serial, seed := device(t, s, needsMFA)
	call := func(form string) (int, string) { return signedAs(t, s, "iam", "nimbus", "", form) }
	step := time.Now().Unix() / totpStep
	for form, want := range map[string]int{
		"Action=EnableMFADevice&UserName=alice&SerialNumber=" + serial: 409,
		"Action=DeleteVirtualMFADevice&SerialNumber=" + serial:         409,
		"Action=CreateVirtualMFADevice&VirtualMFADeviceName=phone":     409,
		"Action=CreateVirtualMFADevice&VirtualMFADeviceName=a/b":       400,
		"Action=ResyncMFADevice&UserName=alice&SerialNumber=" + serial + "&AuthenticationCode1=" + totp(seed, step) + "&AuthenticationCode2=" + totp(seed, step+5): 403,
		"Action=GetMFADevice&UserName=bob&SerialNumber=" + serial: 404,
		"Action=ListVirtualMFADevices&AssignmentStatus=Some":      400,
	} {
		if code, body := call(form); code != want {
			t.Errorf("%s: %d %s", form, code, body)
		}
	}
	// A device five minutes fast is found by two codes, and then its codes count.
	if code, body := call("Action=ResyncMFADevice&UserName=alice&SerialNumber=" + serial + "&AuthenticationCode1=" + totp(seed, step+10) + "&AuthenticationCode2=" + totp(seed, step+11)); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	now := time.Now()
	if s.takeCode(serial, "alice", totp(seed, now.Unix()/totpStep), now, false) {
		t.Error("a code of the right time is taken from a device whose clock is wrong")
	}
	d, _, _ := s.loadMFA(serial)
	later := now.Add(2 * totpStep * time.Second)
	if !s.takeCode(serial, "alice", totp(seed, later.Unix()/totpStep+d.Drift), later, true) {
		t.Error("the next code of that device is refused")
	}
	if code, body := call("Action=TagMFADevice&SerialNumber=" + serial + "&Tags.member.1.Key=a&Tags.member.1.Value=b"); code != 200 {
		t.Errorf("%d %s", code, body)
	}
	if _, body := call("Action=ListMFADeviceTags&SerialNumber=" + serial); inXML(body, "Key") != "a" {
		t.Errorf("%s", body)
	}
	assigned := func(status string) int {
		_, body := call("Action=ListVirtualMFADevices&AssignmentStatus=" + status)
		if err := xml.Unmarshal([]byte(body), new(struct{})); err != nil || strings.Contains(body, "imbus") && !strings.Contains(body, "<UserName>nimbus") {
			t.Errorf("%v %s", err, body)
		}
		return strings.Count(body, "<SerialNumber>")
	}
	if assigned("Assigned") != 1 || assigned("Unassigned") != 0 {
		t.Error("the list goes by assignment")
	}
	if res, _ := s.store.Get(serial); strings.Contains(string(res.Body), res.Secrets[mfaSeed]) || res.Secrets[mfaSeed] == "" {
		t.Error("the seed is in the body")
	}
	for _, form := range []string{"Action=DeactivateMFADevice&UserName=alice&SerialNumber=" + serial, "Action=DeleteVirtualMFADevice&SerialNumber=" + serial} {
		if code, body := call(form); code != 200 {
			t.Errorf("%s: %d %s", form, code, body)
		}
	}
	if s.takeCode(serial, "", "000000", now, false) {
		t.Error("a device that has gone takes codes")
	}
}

func TestAGroupLendsItsPolicies(t *testing.T) {
	s := newEnforcingServer(t, "")
	call := func(want int, form string) string {
		t.Helper()
		code, body := signedAs(t, s, "iam", "nimbus", "", form)
		if code != want {
			t.Fatalf("%s: %d %s", form, code, body)
		}
		return body
	}
	may := func() bool {
		c, _ := s.callerForKey("bob")
		return s.decide(c, "s3:ListAllMyBuckets", "*", s.explainContext(c.Principal)).Allowed
	}
	policy := url.QueryEscape(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:ListAllMyBuckets","Resource":"*"}]}`)
	call(200, "Action=CreateUser&UserName=bob")
	call(200, "Action=CreateGroup&GroupName=readers&Path=/team/")
	call(409, "Action=CreateGroup&GroupName=readers")
	call(200, "Action=PutGroupPolicy&GroupName=readers&PolicyName=p&PolicyDocument="+policy)
	if may() {
		t.Error("bob is in no group and has its policies")
	}
	call(404, "Action=AddUserToGroup&GroupName=readers&UserName=nobody")
	call(200, "Action=AddUserToGroup&GroupName=readers&UserName=bob")
	call(200, "Action=AddUserToGroup&GroupName=readers&UserName=bob")
	if !may() {
		t.Error("bob is in the group and has none of its policies")
	}
	if body := call(200, "Action=GetGroup&GroupName=readers"); strings.Count(body, "<UserName>bob<") != 1 || !strings.Contains(body, ":group/team/readers<") {
		t.Errorf("%s", body)
	}
	call(200, "Action=UpdateGroup&GroupName=readers&NewGroupName=viewers")
	if body := call(200, "Action=ListGroupsForUser&UserName=bob"); inXML(body, "GroupName") != "viewers" || !may() {
		t.Errorf("a group of another name lost its member or its policy: %s", body)
	}
	if body := call(200, "Action=GetGroupPolicy&GroupName=viewers&PolicyName=p"); inXML(body, "GroupName") != "viewers" {
		t.Errorf("%s", body)
	}
	call(409, "Action=DeleteUser&UserName=bob")
	call(409, "Action=DeleteGroup&GroupName=viewers")
	call(200, "Action=RemoveUserFromGroup&GroupName=viewers&UserName=bob")
	if may() {
		t.Error("bob left and kept the policies")
	}
	call(409, "Action=DeleteGroup&GroupName=viewers")
	call(200, "Action=DeleteGroupPolicy&GroupName=viewers&PolicyName=p")
	call(200, "Action=DeleteGroup&GroupName=viewers")
	call(200, "Action=DeleteUser&UserName=bob")
}

// The store finds a name in any case and a policy does not.
func TestANameInOtherLettersIsTheSameResource(t *testing.T) {
	s := newEnforcingServer(t, "")
	for _, form := range []string{"Action=CreateUser&UserName=Alice", "Action=CreateGroup&GroupName=Admins&Path=/a/", "Action=CreateGroup&GroupName=readers",
		"Action=CreateRole&RoleName=ops&AssumeRolePolicyDocument=" + url.QueryEscape(`{"Statement":[]}`),
		"Action=PutRolePolicy&RoleName=ops&PolicyName=p&PolicyDocument=" + url.QueryEscape(`{"Version":"2012-10-17","Statement":[
			{"Effect":"Allow","Action":["iam:*","s3:*","sqs:*","ec2:*"],"Resource":"*"},
			{"Effect":"Deny","Action":"*","Resource":["arn:aws:iam::*:user/Alice","arn:aws:iam::*:group/a/Admins","arn:aws:s3:::secret","arn:aws:s3:::secret/*","arn:aws:sqs:*:*:Pay","arn:aws:ec2:*:*:vpc/vpc-abc"]}]}`)} {
		if code, body := signedAs(t, s, "iam", "nimbus", "", form); code != 200 {
			t.Fatalf("%s: %d %s", form, code, body)
		}
	}
	s3Put(t, s, "/secret", "")
	_ = s.save(&vpc{VpcID: "vpc-abc"}, typeVPC, "v", "")
	sqsCall(t, s, "nimbus", "CreateQueue", `{"QueueName":"Pay"}`)
	for _, form := range []string{"Action=CreateAccessKey&UserName=ALICE", "Action=AddUserToGroup&UserName=Alice&GroupName=ADMINS",
		"Action=UpdateGroup&GroupName=readers&NewGroupName=Admins&NewPath=/a/", "Action=DeleteUser&UserName=alice"} {
		if code, body := signedAs(t, s, "iam", "ops", "", form); code != 403 {
			t.Errorf("%s: %d %s", form, code, body)
		}
	}
	c, _ := s.callerForKey("ops")
	for _, ask := range [][2]string{{"s3:GetObject", "arn:aws:s3:::SECRET/Key"}, {"s3:ListBucket", "arn:aws:s3:::Secret"}, {"sqs:SendMessage", s.queueARN("pay")},
		{"ec2:DeleteVpc", "arn:aws:ec2:us-east-1:000000000000:vpc/VPC-ABC"}} {
		if d := s.decide(c, ask[0], ask[1], nil); d.Allowed {
			t.Errorf("%s on %s", ask[0], ask[1])
		}
	}
	if got := s.storedARN("arn:aws:s3:::SECRET/Key/ONE"); got != "arn:aws:s3:::secret/Key/ONE" {
		t.Error(got) // a key's case is its own
	}
	root := func(want int, form string) {
		t.Helper()
		if code, body := signedAs(t, s, "iam", "nimbus", "", form); code != want {
			t.Errorf("%s: %d %s", form, code, body)
		}
	}
	root(200, "Action=AddUserToGroup&UserName=ALICE&GroupName=ADMINS")
	if len(s.groupsOf("Alice")) != 1 {
		t.Error("a member is kept as the request spelt it")
	}
	root(200, "Action=RemoveUserFromGroup&UserName=alice&GroupName=admins")
	if len(s.groupsOf("Alice")) != 0 {
		t.Error("she is still in it")
	}
	root(200, "Action=UpdateGroup&GroupName=readers&NewGroupName=Readers")
	root(200, "Action=GetGroup&GroupName=Readers")
	root(409, "Action=UpdateGroup&GroupName=Readers&NewGroupName=ADMINS")
	root(400, "Action=UpdateGroup&GroupName=Readers&NewPath=/a/Admins")
	root(400, "Action=CreateGroup&GroupName=x&Path=a")
}
