package main

import (
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vpn"
)

// `nimbus vpn` -- what a site-to-site VPN needs besides its cloud's side: strongSwan,
// which is downloaded once, and somebody at the other end. `connect` runs a customer
// gateway and a computer behind it in a container, set up from the configuration that
// AWS gives for the device, as a person would set up a router.

// vpnImageSize is what building vpn.Image downloads, measured 2026-12-29: 31 packages
// and Alpine itself.
const vpnImageSize = 9_296_531 + 3_852_589

func vpnCLI(args []string) {
	usage := func() {
		fmt.Fprintln(os.Stderr, "usage: nimbus vpn get [--size]\n"+
			"       nimbus vpn connect VPN-CONNECTION [--range CIDR] [--tunnel 1|2] [--host HOST] [--aws-port N]\n"+
			"       nimbus vpn disconnect VPN-CONNECTION")
		os.Exit(2)
	}
	if len(args) == 0 {
		usage()
	}
	verb, id, rest := args[0], "", args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		id, rest = rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("vpn", flag.ExitOnError)
	size := fs.Bool("size", false, "say how much would be downloaded, and download nothing")
	behind := fs.String("range", "", "the network behind the device (default: the connection's first static route)")
	n := fs.Int("tunnel", 1, "which of the two tunnels the device makes")
	host := fs.String("host", "localhost", "hostname Nimbus is reachable on")
	port := fs.Int("aws-port", 4702, "Nimbus's AWS port")
	_ = fs.Parse(rest)
	if fs.NArg() > 0 || (verb == "get") != (id == "") || *n < 1 || *n > 2 {
		usage()
	}
	ctx, cli := context.Background(), docker.NewCLI()
	var err error
	switch verb {
	case "get":
		err = getVPN(ctx, cli, *size)
	case "connect":
		err = connectVPN(ctx, cli, id, *behind, *n, fmt.Sprintf("http://%s:%d", *host, *port))
	case "disconnect":
		err = vpn.StopDevice(ctx, cli, id)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "nimbus: %v\n", err)
		os.Exit(1)
	}
}

func getVPN(ctx context.Context, cli docker.Client, sizeOnly bool) error {
	if !sizeOnly {
		if here, err := cli.ImagePresent(ctx, vpn.Image); err != nil {
			return err
		} else if here {
			fmt.Println("strongSwan is here already.")
			return nil
		}
	}
	fmt.Printf("strongSwan and BIRD, for the containers they run in: %s bytes (%.0f MB) from Alpine Linux\n", commas(vpnImageSize), float64(vpnImageSize)/1e6)
	if sizeOnly {
		return nil
	}
	dir, err := os.MkdirTemp("", "nimbus-vpn-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := vpn.WriteImage(dir); err != nil {
		return err
	}
	fmt.Println("building the container image", vpn.Image)
	return cli.Build(ctx, dir, vpn.Image)
}

// vpnAnswer is as much of DescribeVpnConnections as a device needs.
type vpnAnswer struct {
	Connections []struct {
		Configuration string `xml:"customerGatewayConfiguration"`
		Static        bool   `xml:"options>staticRoutesOnly"`
		Tunnels       []struct {
			Phase1Encryption []string `xml:"phase1EncryptionAlgorithmSet>item>value"`
			Phase1Integrity  []string `xml:"phase1IntegrityAlgorithmSet>item>value"`
			Phase1Groups     []string `xml:"phase1DHGroupNumberSet>item>value"`
			Phase2Encryption []string `xml:"phase2EncryptionAlgorithmSet>item>value"`
			Phase2Integrity  []string `xml:"phase2IntegrityAlgorithmSet>item>value"`
			Phase2Groups     []string `xml:"phase2DHGroupNumberSet>item>value"`
			Versions         []string `xml:"ikeVersionSet>item>value"`
		} `xml:"options>tunnelOptionSet>item"`
		Routes    []string `xml:"routes>item>destinationCidrBlock"`
		Telemetry []struct {
			Status  string `xml:"status"`
			Message string `xml:"statusMessage"`
		} `xml:"vgwTelemetry>item"`
	} `xml:"vpnConnectionSet>item"`
	Error string `xml:"Errors>Error>Message"`
}

func describeVPN(base, id string) (*vpnAnswer, error) {
	form := url.Values{"Action": {"DescribeVpnConnections"}, "Version": {"2016-11-15"}, "VpnConnectionId.1": {id}}
	req, err := http.NewRequest("POST", base+"/", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// The name of the service is what says where the request is to go.
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=nimbus/20260101/us-east-1/ec2/aws4_request, SignedHeaders=host, Signature=0")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking Nimbus about %s: %w", id, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var a vpnAnswer
	if err := xml.Unmarshal(body, &a); err != nil {
		return nil, fmt.Errorf("reading what Nimbus says of %s: %w", id, err)
	}
	if a.Error != "" {
		return nil, errors.New(a.Error)
	}
	if len(a.Connections) != 1 {
		return nil, fmt.Errorf("there is no VPN connection %s", id)
	}
	return &a, nil
}

// deviceFor is the tunnel as the customer's gateway has it.
func deviceFor(a *vpnAnswer, n int, behind string) (t vpn.Tunnel, err error) {
	c := a.Connections[0]
	var doc struct {
		Tunnels []struct {
			Outside      string `xml:"vpn_gateway>tunnel_outside_address>ip_address"`
			Inside       string `xml:"vpn_gateway>tunnel_inside_address>ip_address"`
			ASN          string `xml:"vpn_gateway>bgp>asn"`
			Device       string `xml:"customer_gateway>tunnel_outside_address>ip_address"`
			DeviceInside string `xml:"customer_gateway>tunnel_inside_address>ip_address"`
			DeviceASN    string `xml:"customer_gateway>bgp>asn"`
			Key          string `xml:"ike>pre_shared_key"`
		} `xml:"ipsec_tunnel"`
	}
	if err := xml.Unmarshal([]byte(c.Configuration), &doc); err != nil {
		return t, err
	}
	if len(doc.Tunnels) < n || len(c.Tunnels) < n {
		return t, fmt.Errorf("the configuration has no tunnel %d", n)
	}
	d, o := doc.Tunnels[n-1], c.Tunnels[n-1]
	if behind == "" {
		if len(c.Routes) == 0 {
			return t, errors.New("say with --range what network is behind the device: the connection has no static route")
		}
		behind = c.Routes[0]
	}
	if t.DeviceRanges, err = netip.ParsePrefix(behind); err != nil || !t.DeviceRanges.Addr().Is4() || t.DeviceRanges.Bits() > 30 {
		return t, fmt.Errorf("%s is no IPv4 range that a computer can be in", behind)
	}
	t.DeviceRanges = t.DeviceRanges.Masked()
	t.Range = t.DeviceRanges
	t.Host = computerIn(t.DeviceRanges)
	for _, x := range []struct {
		said string
		into *netip.Addr
	}{{d.Outside, &t.Outside}, {d.Inside, &t.Inside}, {d.Device, &t.Device}, {d.DeviceInside, &t.DeviceInside}} {
		if *x.into, err = netip.ParseAddr(x.said); err != nil {
			return t, err
		}
	}
	number := func(s string) uint32 { v, _ := strconv.ParseUint(s, 10, 32); return uint32(v) }
	t.Key, t.Dynamic, t.ASN, t.DeviceASN = d.Key, !c.Static, number(d.ASN), number(d.DeviceASN)
	t.Versions = o.Versions
	t.IKE = vpn.Ciphers{Encryption: o.Phase1Encryption, Integrity: o.Phase1Integrity, Groups: o.Phase1Groups}
	t.ESP = vpn.Ciphers{Encryption: o.Phase2Encryption, Integrity: o.Phase2Integrity, Groups: o.Phase2Groups}
	return t, nil
}

// computerIn is the tenth address of a range, or the first of a small one.
func computerIn(p netip.Prefix) netip.Addr {
	n := uint32(10)
	if p.Bits() > 28 {
		n = 1
	}
	four := p.Addr().As4()
	binary.BigEndian.PutUint32(four[:], binary.BigEndian.Uint32(four[:])+n)
	return netip.AddrFrom4(four)
}

func connectVPN(ctx context.Context, cli docker.Client, id, behind string, n int, base string) error {
	a, err := describeVPN(base, id)
	if err != nil {
		return err
	}
	t, err := deviceFor(a, n, behind)
	if err != nil {
		return err
	}
	if t.End, err = vpn.EndOf(ctx, cli, id, t.Outside); err != nil {
		if len(a.Connections[0].Telemetry) >= n {
			return fmt.Errorf("%w: %s", err, a.Connections[0].Telemetry[n-1].Message)
		}
		return err
	}
	if err := vpn.StartDevice(ctx, cli, id, t); err != nil {
		return err
	}
	for range 40 {
		if a, err = describeVPN(base, id); err == nil && len(a.Connections[0].Telemetry) >= n && a.Connections[0].Telemetry[n-1].Status == "UP" {
			fmt.Printf("Tunnel %d is up, from %s to %s.\nThe computer behind the device is %s and answers HTTP. To ask from it:\n  docker exec %s wget -qO- http://ADDRESS\n",
				n, t.Device, t.Outside, t.Host, vpn.DeviceName(id))
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("the tunnel is not up after 40 seconds; docker logs %s says what the device thinks", vpn.DeviceName(id))
}
