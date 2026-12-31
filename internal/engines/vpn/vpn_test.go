package vpn

import (
	"context"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func tunnel(n string) Tunnel {
	return Tunnel{Outside: netip.MustParseAddr("198.18.200." + n), Device: netip.MustParseAddr("203.0.113.5"),
		Inside: netip.MustParseAddr("169.254.1" + n + ".1"), DeviceInside: netip.MustParseAddr("169.254.1" + n + ".2"),
		Key: "abc.def_12" + n, Range: netip.MustParsePrefix("10.0.0.0/16"), ASN: 64512, DeviceASN: 65000}
}

func TestWhatAnEndIsTold(t *testing.T) {
	if got := (Ciphers{}).proposals(false); !strings.HasPrefix(got, "aes128-aes256-sha1-sha256-sha384-sha512-modp1024-modp1536-modp2048-") ||
		!strings.Contains(got, ",aes128gcm16-aes256gcm16-modp1024-") {
		t.Error(got)
	}
	c := Ciphers{Encryption: []string{"AES256-GCM-16"}, Integrity: []string{"SHA2-384"}, Groups: []string{"20"}}
	if got := c.proposals(true) + " " + c.proposals(false); got != "aes256gcm16-prfsha384-ecp384 aes256gcm16-ecp384" {
		t.Error(got)
	}
	if err := (Ciphers{Groups: []string{"3"}}).Check(); err == nil || !strings.Contains(err.Error(), "2, 5, 14") {
		t.Error(err)
	}
	for _, key := range []string{"", `a"b`, "a\nb", "a b", "a$(x)"} {
		bad := tunnel("1")
		bad.Key = key
		if _, err := bad.env(); err == nil {
			t.Errorf("a key of %q leaves its quotes", key)
		}
	}
}

func TestWhenAnEndMakesNewKeys(t *testing.T) {
	never := 0
	for want, x := range map[string]Tunnel{
		"28530 3330 3600 270 270 1024": {},
		"27000 1800 3600 1800 0 64":    {Margin: 1800, Fuzz: &never, ReplayWindow: 64},
		"840 840 900 60 60 1024":       {IKELifetime: 900, ESPLifetime: 900, Margin: 60},
	} {
		x.Key = "abcdefgh"
		e, err := x.env()
		if got := strings.Join([]string{e["IKE_REKEY"], e["ESP_REKEY"], e["ESP_SECONDS"], e["MARGIN"], e["FUZZ"], e["REPLAY"]}, " "); got != want || err != nil {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

func TestAnEndIsReplacedWhenItsTunnelIsAnother(t *testing.T) {
	f := docker.NewFakeFor(t)
	f.Images[Image] = true
	net := cloudnet.New(cloudnet.Config{Want: func(string) cloudnet.Want { return cloudnet.Want{Open: true} }}, f)
	e := &Engine{Docker: func() docker.Client { return f }, NamePrefix: "nimbus-vpn", Net: net}
	ctx := context.Background()
	one := tunnel("1")
	for i, want := range []int{1, 1, 2} {
		if i == 2 {
			one.Key = "another_key"
		}
		if err := e.Up(ctx, "vpn-1", "1", "vpn-1/1", one); err != nil {
			t.Fatal(err)
		}
		if len(f.Runs) != want {
			t.Error(i, len(f.Runs), "were run")
		}
	}
	o := f.Runs[0]
	if o.Env["OUTSIDE"] != "198.18.200.1" || o.Env["LOCAL"] != "0.0.0.0/0" || o.Labels[docker.LabelResource] != "vpn-1" || o.Privileged {
		t.Error(o)
	}
	if err := e.Down(ctx, "vpn-1", "1"); err != nil {
		t.Error(err)
	}
	if _, err := e.Ask(ctx, "vpn-1", "1"); err == nil {
		t.Error("an end that is gone says something")
	}
}

// With a real Docker: two ends of a cloud's, an instance of its network, and a device
// with a computer behind it.
func TestARealTunnelCarriesTraffic(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") == "" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run it")
	}
	cli, ctx := docker.NewCLI(), context.Background()
	if here, _ := cli.ImagePresent(ctx, Image); !here {
		dir := t.TempDir()
		if err := WriteImage(dir); err != nil {
			t.Fatal(err)
		}
		if err := cli.Build(ctx, dir, Image); err != nil {
			t.Fatal(err)
		}
	}
	const id, instance = "vpn-realtest", "nimbus-vpntest-instance"
	leads := id + "/1"
	var net *cloudnet.Net
	net = cloudnet.New(cloudnet.Config{NamePrefix: "nimbus-vpntest", FilterImage: "rancher/k3s:v1.34.12-k3s1", Want: func(who string) cloudnet.Want {
		if n, ok := strings.CutPrefix(who, id+"/"); ok {
			return cloudnet.Want{Open: true, IP: tunnel(n).Outside.String(), Within: []string{"10.0.0.0/16"}, Peers: map[string]string{"10.0.1.5": instance}}
		}
		return cloudnet.Want{IP: "10.0.1.5", Within: []string{"10.0.0.0/16"}, Via: map[string]string{"192.168.50.0/24": leads}, Filter: true,
			In: []cloudnet.Rule{{Peer: "192.168.50.0/24", Proto: "tcp", Ports: &[2]int{80, 80}}}, Out: []cloudnet.Rule{{}}}
	}}, cli)
	e := &Engine{Docker: func() docker.Client { return cli }, NamePrefix: "nimbus-vpntest", Net: net}
	t.Cleanup(func() {
		_ = cli.Remove(ctx, DeviceName(id))
		_ = cli.Remove(ctx, instance)
		_ = e.Down(ctx, id, "1")
		_ = e.Down(ctx, id, "2")
	})
	_ = cli.Remove(ctx, instance)
	if _, err := cli.Run(ctx, docker.RunOptions{Name: instance, Image: cloudnet.RouteImage, Args: []string{"sh", "-c",
		`serve() { while true; do printf 'HTTP/1.0 200 OK\r\n\r\nhello from the instance' | nc -l -p $1 >/dev/null; done; }; serve 81 & serve 80`}}); err != nil {
		t.Fatal(err)
	}
	net.Up(ctx, instance, instance)
	for _, n := range []string{"1", "2"} {
		if err := e.Up(ctx, id, n, id+"/"+n, func() Tunnel { x := tunnel(n); x.Dynamic = true; return x }()); err != nil {
			t.Fatal(err)
		}
	}
	get := func(from, url string) string {
		out, _ := cli.Exec(ctx, from, "sh", "-c", "wget -T 2 -qO- "+url+"; true")
		return strings.TrimSpace(string(out))
	}
	device := func(n string, change func(*Tunnel)) {
		t.Helper()
		x := tunnel(n)
		x.Host, x.DeviceRanges = netip.MustParseAddr("192.168.50.10"), netip.MustParsePrefix("192.168.50.0/24")
		change(&x)
		var err error
		if x.End, err = EndOf(ctx, cli, id, x.Outside); err != nil {
			t.Fatal(err)
		}
		if err := StartDevice(ctx, cli, id, x); err != nil {
			t.Fatal(err)
		}
	}
	until := func(n string, ok func(State) bool) State {
		t.Helper()
		var s State
		for range 30 {
			if s, _ = e.Ask(ctx, id, n); ok(s) {
				return s
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Errorf("tunnel %s is %v", n, s)
		return s
	}
	up := func(s State) bool { return s.Up }

	if got := get(instance, "http://192.168.50.10"); got != "" {
		t.Error("there is no tunnel, and the instance got", got)
	}
	device("1", func(x *Tunnel) { x.Key = "not_the_key" })
	time.Sleep(3 * time.Second)
	if s, err := e.Ask(ctx, id, "1"); s.Up || err != nil {
		t.Error("with the wrong key:", s, err)
	}
	device("1", func(*Tunnel) {})
	until("1", func(s State) bool { return s.Up && len(s.Routes) == 1 && s.Routes[0].String() == "192.168.50.0/24" })
	if got := get(instance, "http://192.168.50.10"); got != "hello from 192.168.50.10" {
		t.Error("the instance got", got)
	}
	if got := get(DeviceName(id), "http://10.0.1.5"); got != "hello from the instance" {
		t.Error("the other side got", got)
	}
	if got := get(DeviceName(id), "http://10.0.1.5:81"); got != "" {
		t.Error("the security group lets it in nowhere but at 80:", got)
	}
	// The other tunnel, as an old device would make it.
	device("2", func(x *Tunnel) {
		x.Versions = []string{"ikev1"}
		x.IKE = Ciphers{[]string{"AES128"}, []string{"SHA1"}, []string{"2"}}
		x.ESP = x.IKE
	})
	if s, _ := e.Ask(ctx, id, "1"); s.Up {
		t.Error("the device made another tunnel, and did not say goodbye in the first")
	}
	until("2", up)
	leads = id + "/2"
	net.Settle(ctx)
	if got := get(instance, "http://192.168.50.10"); got != "hello from 192.168.50.10" {
		t.Error("over the second tunnel the instance got", got)
	}
	device("2", func(*Tunnel) {}) // with IKEv2, whose patience is another
	until("2", up)
	// A device that is gone without a word: AWS's default is 30 seconds.
	if err := cli.Remove(ctx, DeviceName(id)); err != nil {
		t.Fatal(err)
	}
	gone := time.Now()
	for s := (State{Up: true}); s.Up && time.Since(gone) < time.Minute; time.Sleep(time.Second) {
		s, _ = e.Ask(ctx, id, "2")
	}
	if d := time.Since(gone); d > 55*time.Second {
		t.Error("its tunnel stands", d, "after the device went")
	}
	leads = ""
	net.Settle(ctx)
	if got := get(instance, "http://192.168.50.10"); got != "" {
		t.Error("nothing leads there, and the instance got", got)
	}
}
