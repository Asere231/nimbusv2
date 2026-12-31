package funcs

import (
	"context"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// A delete can take the function away in the moment after its new container
// has started. The call must fail and not take Nimbus with it.
func TestAFunctionDeletedWhileItIsRenewedIsAnErrorAndNoCrash(t *testing.T) {
	e := New(Config{NamePrefix: "nimbus-lambda", Dir: t.TempDir(),
		Renew: func(context.Context, *Function) (*Function, error) { return nil, nil }}, docker.NewFakeFor(t))
	fn := &Function{ResourceID: "arn:x", Name: "x", Container: "x", Until: time.Now()}
	e.Put(fn)
	if _, err := e.Invoke(context.Background(), fn, nil, time.Second); err == nil {
		t.Fatal("no error for a function that is gone")
	}
}
