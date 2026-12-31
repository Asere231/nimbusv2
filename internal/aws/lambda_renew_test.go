package aws

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/funcs"
)

// A Lambda's credentials run out, and the function goes on working: its
// container is replaced between two calls, as real Lambda replaces an
// execution environment.

const writerARN = "arn:aws:lambda:us-east-1:000000000000:function:writer"

func renewServer(t *testing.T) (*Server, *docker.Fake) {
	t.Helper()
	s, f := newLambdaTestServer(t)
	key, err := core.EnsureSigningKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.signing, f.Answer = key, true
	createWriter(t, s)
	for end := time.Now().Add(10 * time.Second); s.lambda.Get(writerARN) == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the function has no container")
		}
	}
	s.waitForStarts()
	return s, f
}

func (s *Server) tokenRefused(token string, at time.Time) *apiError {
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-Amz-Security-Token", token)
	return s.checkSessionToken(r, at)
}

// runningOut puts the container's end this far away, as if it had run that long.
func runningOut(s *Server, arn string, left time.Duration) *funcs.Function {
	old := *s.lambda.Get(arn)
	old.Until = time.Now().Add(left)
	s.lambda.Put(&old)
	return &old
}

func TestALambdasCredentialsRunOut(t *testing.T) {
	s, _ := renewServer(t)
	token := s.lambda.Get(writerARN).Env["AWS_SESSION_TOKEN"]
	if err := s.tokenRefused(token, time.Now()); err != nil {
		t.Fatalf("a new container's token is refused: %v", err)
	}
	if err := s.tokenRefused(token, time.Now().Add(lambdaCredentialLife+time.Minute)); err == nil || err.Code != "ExpiredTokenException" {
		t.Fatalf("after its life the token answered %v", err)
	}
	if until := s.lambda.Get(writerARN).Until; !s.lambda.Get(writerARN).Until.After(time.Now().Add(11 * time.Hour)) {
		t.Errorf("the container ends at %v", until)
	}
}

func TestACallThatFindsTooLittleTimeLeftGetsANewContainer(t *testing.T) {
	s, f := renewServer(t)
	old := runningOut(s, writerARN, 30*time.Second)
	runs := len(f.Runs)
	if rec := invokeAs(t, s, "RequestResponse", "writer", "{}"); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	now := s.lambda.Get(writerARN)
	if len(f.Runs) != runs+1 || now == old || !now.Until.After(time.Now().Add(11*time.Hour)) {
		t.Fatalf("%d starts, ends %v", len(f.Runs)-runs, now.Until)
	}
	if err := s.tokenRefused(now.Env["AWS_SESSION_TOKEN"], time.Now().Add(11*time.Hour)); err != nil {
		t.Errorf("the new one's token: %v", err)
	}
	if invokeAs(t, s, "RequestResponse", "writer", "{}"); len(f.Runs) != runs+1 {
		t.Error("the next call replaced it again")
	}
}

func TestAContainerWithTimeLeftIsKept(t *testing.T) {
	s, f := renewServer(t)
	runningOut(s, writerARN, 10*time.Minute)
	runs := len(f.Runs)
	if rec := invokeAs(t, s, "RequestResponse", "writer", "{}"); rec.Code != 200 || len(f.Runs) != runs {
		t.Fatalf("%d, %d starts", rec.Code, len(f.Runs)-runs)
	}
}

func TestManyCallsAtOnceReplaceAContainerOnce(t *testing.T) {
	s, f := renewServer(t)
	runningOut(s, writerARN, time.Second)
	runs, codes := len(f.Runs), make(chan int, 8)
	for i := 0; i < 8; i++ {
		go func() { codes <- invokeAs(t, s, "RequestResponse", "writer", "{}").Code }()
	}
	for i := 0; i < 8; i++ {
		if c := <-codes; c != 200 {
			t.Errorf("a call answered %d", c)
		}
	}
	if len(f.Runs) != runs+1 {
		t.Errorf("%d starts, want 1", len(f.Runs)-runs)
	}
}

func TestAPublishedVersionIsReplacedToo(t *testing.T) {
	s, f := renewServer(t)
	publish(t, s, "writer", "{}")
	if rec, _ := lambdaCall(t, s, "POST", "/2015-03-31/functions/writer/invocations?Qualifier=1", "{}"); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	runningOut(s, writerARN+":1", time.Second)
	runs := len(f.Runs)
	if rec, _ := lambdaCall(t, s, "POST", "/2015-03-31/functions/writer/invocations?Qualifier=1", "{}"); rec.Code != 200 || len(f.Runs) != runs+1 {
		t.Fatalf("%d %s, %d starts", rec.Code, rec.Body, len(f.Runs)-runs)
	}
	if name := f.Runs[runs].Name; !strings.Contains(name, "writer-1") {
		t.Errorf("the version's container is called %s", name)
	}
}

// Docker away for a moment must not cost the function.
func TestAReplacementThatFailsIsTriedAgain(t *testing.T) {
	s, f := renewServer(t)
	runningOut(s, writerARN, time.Second)
	f.SetUnavailable(true)
	if rec := invokeAs(t, s, "RequestResponse", "writer", "{}"); rec.Code == 200 {
		t.Fatal("it ran with credentials that had run out")
	}
	f.SetUnavailable(false)
	if rec := invokeAs(t, s, "RequestResponse", "writer", "{}"); rec.Code != 200 {
		t.Fatalf("and then: %d %s", rec.Code, rec.Body)
	}
}

// The next process has to know when a container it adopts runs out.
func TestAnAdoptedContainerKeepsItsEnd(t *testing.T) {
	s, f := renewServer(t)
	want := s.lambda.Get(writerARN).Until.Unix()
	e := funcs.New(funcs.Config{NamePrefix: "nimbus-lambda", Dir: t.TempDir()}, f)
	e.Reattach(t.Context(), func(string) bool { return true })
	if got := e.Get(writerARN); got == nil || got.Until.Unix() != want {
		t.Fatalf("%+v, want %d", got, want)
	}
}

// With --persist and no signing key the next process could not check a
// deadline, and would refuse a function that is running.
func TestWithoutASigningKeyAPersistedLambdaHasNoDeadline(t *testing.T) {
	s := newTestServer(t)
	if s.lambdaDeadline(time.Now()).IsZero() {
		t.Error("no deadline where nothing outlives the process")
	}
	s.cfg.DataDir = t.TempDir()
	if !s.lambdaDeadline(time.Now()).IsZero() {
		t.Error("a deadline nobody could check")
	}
	token := s.lambdaSessionToken("arn:aws:iam::000000000000:role/r", writerARN, time.Time{})
	if err := s.tokenRefused(token, time.Now().Add(1000*time.Hour)); err != nil {
		t.Errorf("a token with no deadline: %v", err)
	}
}

func TestALambdaIsStillNamedByItsCredentials(t *testing.T) {
	s, _ := renewServer(t)
	for _, token := range []string{s.lambda.Get(writerARN).Env["AWS_SESSION_TOKEN"],
		s.lambdaSessionToken(roleOfWriter(t, s), writerARN, time.Time{})} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set("X-Amz-Security-Token", token)
		if got := s.callerResource(r); got != writerARN {
			t.Errorf("%s named %q", token, got)
		}
	}
}

func roleOfWriter(t *testing.T, s *Server) string {
	t.Helper()
	fn, aerr := s.loadFunction("writer")
	if aerr != nil {
		t.Fatal(aerr)
	}
	return fn.Role
}

// A token with its end cut off is not the form that never had one: it proves
// nothing about who is calling.
func TestATokenWithItsEndCutOffNamesNobody(t *testing.T) {
	s, _ := renewServer(t)
	cut, _, _ := strings.Cut(s.lambda.Get(writerARN).Env["AWS_SESSION_TOKEN"], ".")
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-Amz-Security-Token", cut)
	if got := s.callerResource(r); got != "" {
		t.Errorf("it named %q", got)
	}
}
