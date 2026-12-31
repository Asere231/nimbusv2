// Package vpn runs the ends of site-to-site VPN tunnels: strongSwan and BIRD, each
// end in a container of its own.
//
// It is IPsec as a real gateway speaks it. The kernel that containers run on does the
// encryption, strongSwan the key exchange (IKEv1 and IKEv2 with a pre-shared key),
// and BIRD speaks BGP inside the tunnel where routes are not static. Two ends in one
// container would fight over the kernel's one policy for everything, so a connection
// with two tunnels is two containers, as AWS's two endpoints are two machines.
//
// The end is on a network of a cloud's by cloudnet, whose instances have a route to
// it for what is on the other side. An address outside of the tunnel is one that
// nobody has on the internet: a device reaches it by a route to the container.
package vpn

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

//go:embed image
var files embed.FS

// Image is what every end runs. Another number is another image: change it with
// anything in image/.
const Image = "nimbus/vpn:2"

// Role is the docker label of an end, and DeviceRole of what `nimbus vpn` starts.
const (
	Role       = "vpn"
	DeviceRole = "vpn-device"
	labelSetUp = "nimbus.vpn"
	// Whose tunnel it is, for a device that looks for it.
	labelOutside = "nimbus.vpn.outside"
)

// WriteImage writes what Image is built from.
func WriteImage(dir string) error {
	all, err := files.ReadDir("image")
	if err != nil {
		return err
	}
	for _, f := range all {
		b, err := files.ReadFile("image/" + f.Name())
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, f.Name()), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Tunnel is one tunnel, as both sides have to know it.
type Tunnel struct {
	Outside      netip.Addr // the cloud's address on the internet
	Device       netip.Addr // the other side's, which it says it is
	Inside       netip.Addr // the cloud's address in the tunnel
	DeviceInside netip.Addr
	Key          string

	Range         netip.Prefix // the network's
	Local, Remote netip.Prefix // what may go through; not valid is everything
	Dynamic       bool         // routes by BGP
	ASN           uint32
	DeviceASN     uint32

	Versions     []string // ikev1, ikev2; none is both
	IKE, ESP     Ciphers
	DPDTimeout   int // seconds
	IKELifetime  int
	ESPLifetime  int
	Margin       int        // so long before a lifetime ends there is a new key
	Fuzz         *int       // and up to so many percent of that sooner
	ReplayWindow int        // packets
	End          netip.Addr // for a device: the container of the cloud's end
	Host         netip.Addr // for a device: the computer behind it
	DeviceRanges netip.Prefix
}

// Ciphers are what one phase may use, by AWS's names. None of a kind is all.
type Ciphers struct{ Encryption, Integrity, Groups []string }

var (
	encryption = map[string]string{"AES128": "aes128", "AES256": "aes256", "AES128-GCM-16": "aes128gcm16", "AES256-GCM-16": "aes256gcm16"}
	integrity  = map[string]string{"SHA1": "sha1", "SHA2-256": "sha256", "SHA2-384": "sha384", "SHA2-512": "sha512"}
	groups     = map[string]string{"2": "modp1024", "5": "modp1536", "14": "modp2048", "15": "modp3072", "16": "modp4096", "17": "modp6144",
		"18": "modp8192", "19": "ecp256", "20": "ecp384", "21": "ecp521", "22": "modp1024s160", "23": "modp2048s224", "24": "modp2048s256"}
)

// Check says what of the ciphers there is not.
func (c Ciphers) Check() error {
	for _, k := range []struct {
		of    []string
		known map[string]string
	}{{c.Encryption, encryption}, {c.Integrity, integrity}, {c.Groups, groups}} {
		for _, name := range k.of {
			if k.known[name] == "" {
				return fmt.Errorf("%q is not one of %s", name, strings.Join(names(k.known), ", "))
			}
		}
	}
	return nil
}

func names(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b string) int {
		x, xerr := strconv.Atoi(a)
		y, yerr := strconv.Atoi(b)
		if xerr == nil && yerr == nil {
			return x - y
		}
		return strings.Compare(a, b)
	})
	return out
}

// proposals has a cipher that authenticates in a list of its own, as IKE wants a hash
// for its keys there and none beside it.
func (c Ciphers) proposals(ike bool) string {
	pick := func(asked []string, known map[string]string) []string {
		if len(asked) == 0 {
			asked = names(known)
		}
		var out []string
		for _, a := range asked {
			out = append(out, known[a])
		}
		return out
	}
	var plain, both []string
	for _, e := range pick(c.Encryption, encryption) {
		if strings.Contains(e, "gcm") {
			both = append(both, e)
		} else {
			plain = append(plain, e)
		}
	}
	hashes, dh := pick(c.Integrity, integrity), pick(c.Groups, groups)
	var out []string
	if len(plain) > 0 {
		out = append(out, strings.Join(slices.Concat(plain, hashes, dh), "-"))
	}
	if len(both) > 0 {
		if ike {
			for _, h := range hashes {
				both = append(both, "prf"+h)
			}
		}
		out = append(out, strings.Join(slices.Concat(both, dh), "-"))
	}
	return strings.Join(out, ",")
}

// env is the tunnel for the scripts in image/.
func (t Tunnel) env() (map[string]string, error) {
	if !GoodKey(t.Key) {
		return nil, fmt.Errorf("the pre-shared key has characters that none may have")
	}
	version := "0"
	if len(t.Versions) == 1 {
		version = strings.TrimPrefix(t.Versions[0], "ikev")
	}
	all := func(p netip.Prefix) string {
		if !p.IsValid() {
			return "0.0.0.0/0"
		}
		return p.Masked().String()
	}
	life := func(n, otherwise int) int {
		if n == 0 {
			return otherwise
		}
		return n
	}
	ike, esp, margin, fuzz := life(t.IKELifetime, 28800), life(t.ESPLifetime, 3600), life(t.Margin, 270), 100
	if t.Fuzz != nil {
		fuzz = *t.Fuzz
	}
	return map[string]string{
		"PATIENCE": patience(t.DPDTimeout), "OUTSIDE": t.Outside.String(), "DEVICE": t.Device.String(), "INSIDE": t.Inside.String(), "DEVICE_INSIDE": t.DeviceInside.String(),
		"KEY": t.Key, "RANGE": t.Range.Masked().String(), "LOCAL": all(t.Local), "REMOTE": all(t.Remote), "DYNAMIC": strconv.FormatBool(t.Dynamic),
		"ASN": strconv.FormatUint(uint64(t.ASN), 10), "DEVICE_ASN": strconv.FormatUint(uint64(t.DeviceASN), 10), "VERSION": version,
		"IKE": t.IKE.proposals(true), "ESP": t.ESP.proposals(false),
		"IKE_REKEY": strconv.Itoa(ike - margin), "ESP_REKEY": strconv.Itoa(esp - margin), "ESP_SECONDS": strconv.Itoa(esp),
		"MARGIN": strconv.Itoa(margin), "FUZZ": strconv.Itoa(margin * fuzz / 100), "REPLAY": strconv.Itoa(life(t.ReplayWindow, 1024)), "DPD_SECONDS": strconv.Itoa(life(t.DPDTimeout, 30)),
	}, nil
}

// patience is strongSwan's retransmit_timeout for a device that has been silent for so
// many seconds: it waits that long, and 1.3 times longer each of six more times, which
// comes to 17.58 times as long.
func patience(dpd int) string {
	if dpd == 0 {
		dpd = 30
	}
	return strconv.FormatFloat(float64(dpd)/17.58, 'f', 2, 64)
}

// GoodKey is AWS's rule for one, and what keeps it inside its quotes.
func GoodKey(k string) bool {
	return k != "" && !strings.ContainsFunc(k, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_')
	})
}

// Engine starts and stops the cloud's ends.
type Engine struct {
	Docker     func() docker.Client
	NamePrefix string
	Net        *cloudnet.Net
}

func (e *Engine) container(id, tunnel string) string {
	return docker.Name(e.NamePrefix, id, id+"-"+tunnel)
}

// Here says whether the image is.
func (e *Engine) Here(ctx context.Context) (bool, error) { return e.Docker().ImagePresent(ctx, Image) }

// Up sees to it that a tunnel's end runs as t says, for the connection id; member is
// what cloudnet knows it by. One that does already is left alone.
func (e *Engine) Up(ctx context.Context, id, tunnel, member string, t Tunnel) error {
	env, err := t.env()
	if err != nil {
		return err
	}
	d, name, setUp := e.Docker(), e.container(id, tunnel), digest(env)
	if c, err := d.Inspect(ctx, name); err == nil {
		if c.Running && c.Labels[labelSetUp] == setUp {
			if !e.Net.Has(name) {
				e.Net.Adopt(ctx, name, member)
			}
			return nil
		}
		if err := e.remove(ctx, name); err != nil {
			return err
		}
	}
	if _, err := d.Run(ctx, docker.RunOptions{Name: name, Image: Image, Entrypoint: "/bin/sh", Args: []string{"/end"}, Env: env, CapAdd: []string{"NET_ADMIN"},
		Labels: map[string]string{docker.LabelResource: id, docker.LabelRole: Role, labelSetUp: setUp, labelOutside: env["OUTSIDE"]}}); err != nil {
		return err
	}
	e.Net.Up(ctx, name, member)
	return nil
}

func digest(env map[string]string) string {
	sum := sha256.Sum256([]byte(fmt.Sprint(env))) // which prints a map in order
	return hex.EncodeToString(sum[:8])
}

func (e *Engine) remove(ctx context.Context, name string) error {
	e.Net.Down(name)
	return e.Docker().Remove(ctx, name)
}

// Down removes a tunnel's end.
func (e *Engine) Down(ctx context.Context, id, tunnel string) error {
	return e.remove(ctx, e.container(id, tunnel))
}

// State is what an end says of its tunnel.
type State struct {
	Up     bool
	Routes []netip.Prefix // that the other side announced
}

// Ask is an error for an end that does not run.
func (e *Engine) Ask(ctx context.Context, id, tunnel string) (State, error) {
	out, err := e.Docker().Exec(ctx, e.container(id, tunnel), "sh", "/status")
	if err != nil {
		return State{}, err
	}
	var s State
	for _, line := range strings.Fields(string(out)) {
		if line == "up" {
			s.Up = true
		} else if p, err := netip.ParsePrefix(line); err == nil && p.Addr().Is4() {
			s.Routes = append(s.Routes, p.Masked())
		}
	}
	if !s.Up {
		s.Routes = nil // BGP takes half a minute longer to notice
	}
	slices.SortFunc(s.Routes, func(a, b netip.Prefix) int { return strings.Compare(a.String(), b.String()) })
	return s, nil
}

// DeviceName is the container that stands for a connection's customer gateway.
func DeviceName(id string) string { return "nimbus-vpn-device-" + docker.SanitiseName(id) }

// EndOf is the address, among containers, of a tunnel's end of the cloud's.
func EndOf(ctx context.Context, d docker.Client, id string, outside netip.Addr) (netip.Addr, error) {
	all, err := d.List(ctx, docker.LabelResource+"="+id)
	if err != nil {
		return netip.Addr{}, err
	}
	for _, c := range all {
		if c.Labels[docker.LabelRole] != Role {
			continue
		}
		full, err := d.Inspect(ctx, c.Name)
		if err != nil || full.Labels[labelOutside] != outside.String() {
			continue
		}
		return netip.ParseAddr(full.IP)
	}
	return netip.Addr{}, fmt.Errorf("the end of %s at %s does not run", id, outside)
}

// StopDevice has the device say goodbye first, or the cloud's end would go on sending
// into its tunnel until it noticed.
func StopDevice(ctx context.Context, d docker.Client, id string) error {
	_ = d.Stop(ctx, DeviceName(id))
	return d.Remove(ctx, DeviceName(id))
}

// StartDevice runs a customer gateway for a tunnel, with one computer behind it that
// answers HTTP.
func StartDevice(ctx context.Context, d docker.Client, id string, t Tunnel) error {
	env, err := t.env()
	if err != nil {
		return err
	}
	env["END"], env["HOST"], env["RANGE"] = t.End.String(), t.Host.String(), t.DeviceRanges.Masked().String()
	_ = StopDevice(ctx, d, id)
	_, err = d.Run(ctx, docker.RunOptions{Name: DeviceName(id), Image: Image, Entrypoint: "/bin/sh", Args: []string{"/device"}, Env: env, CapAdd: []string{"NET_ADMIN"},
		Labels: map[string]string{docker.LabelRole: DeviceRole}})
	return err
}
