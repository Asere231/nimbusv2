package mqtt

import (
	"fmt"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/mqtt/mqtttest"
)

// A message published as somebody subscribes reaches them once: as it is
// published, or as what is retained. Until 2026-12-26 what is retained was
// looked up after the subscription was made, so it could be both.
func TestAMessageRetainedWhileSomebodySubscribesComesOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, "")
	pub, sub := b.join(5, "pub"), b.join(5, "sub")
	came := map[string]int{}
	take := func(p mqtttest.Packet) {
		if p.Type == mqtttest.Publish {
			came[p.Topic]++
			sub.Ack(p.ID)
		}
	}
	for i := range 300 {
		topic, done := fmt.Sprintf("once/%d", i), make(chan struct{})
		go func() {
			defer close(done)
			pub.Publish(topic, "x", 3)
			pub.Reply(mqtttest.Puback)
		}()
		sub.Send(8<<4|2, append(append([]byte{byte((i + 1) >> 8), byte(i + 1), 0, 0, byte(len(topic))}, topic...), 1))
		for p := sub.Next(); p.Type != mqtttest.Suback; p = sub.Next() {
			take(p)
		}
		<-done
	}
	for p, ok := sub.Within(300 * time.Millisecond); ok; p, ok = sub.Within(300 * time.Millisecond) {
		take(p)
	}
	for i := range 300 {
		if n := came[fmt.Sprintf("once/%d", i)]; n != 1 {
			t.Fatalf("the message of round %d came %d times", i, n)
		}
	}
}
