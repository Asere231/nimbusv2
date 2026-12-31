package aws

import (
	"context"
	"io"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/vm"
	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

func TestAVolumeGoesWhereItIsAttached(t *testing.T) {
	s, f := instanceServer(t)
	s.vms.SetMachines(vmtest.Machines(t, f))
	f.Images["ubuntu:24.04"] = true
	var mu sync.Mutex
	plugged := 0
	var broken atomic.Bool
	f.ExecStreamFunc = func(_ string, cmd []string, in io.Reader, _, _ io.Writer) int {
		_, _ = io.Copy(io.Discard, in)
		if strings.Contains(strings.Join(cmd, " "), "device_add") {
			mu.Lock()
			plugged++
			mu.Unlock()
			if broken.Load() {
				return 1
			}
		}
		return 0
	}
	one := func(q, name string) string { t.Helper(); return field(t, mustEC2(t, s, q), name) }
	refused := func(q, code string) {
		t.Helper()
		if status, body := ec2(t, s, q); status != 400 || !strings.Contains(string(body), "<Code>"+code+"</Code>") {
			t.Errorf("%s: %d %s, want %s", q, status, body, code)
		}
	}
	const machine = "&TagSpecification.1.ResourceType=instance&TagSpecification.1.Tag.1.Key=nimbus%3Avm&TagSpecification.1.Tag.1.Value=true"
	sub := subnetIn(t, s, makeVPC(t, s, "10.0.0.0/16", "v"), "10.0.1.0/24")
	az := s.liveInstance(launched(t, s, "SubnetId="+sub)).Placement.AvailabilityZone

	vol := one("Action=CreateVolume&AvailabilityZone="+az+"&Size=10&VolumeType=gp3", "volumeId")
	if v := s.volume(vol); v.Iops != 3000 || v.Throughput != 125 || v.Status != "available" {
		t.Errorf("%+v", v)
	}
	first, second := launched(t, s, "SubnetId="+sub+machine), launched(t, s, "SubnetId="+sub+machine)
	attach := func(id string) string {
		return "Action=AttachVolume&Device=/dev/sdf&VolumeId=" + vol + "&InstanceId=" + id
	}
	settled := func(status, on string) {
		t.Helper()
		s.waitForStarts()
		v := s.volume(vol)
		if a := v.on(); v.Status != status || (a == nil) != (on == "") || a != nil && (a.InstanceID != on || a.Status != "attached") || v.Note != "" {
			t.Errorf("%+v", v)
		}
	}
	if got := one(attach(first), "status"); got != "attaching" {
		t.Error(got)
	}
	settled("in-use", first)
	refused(attach(second), "VolumeInUse")
	refused("Action=DeleteVolume&VolumeId="+vol, "VolumeInUse")
	want := vm.Disk{ID: vol, GB: 10, Links: []string{"sdf", "xvdf", "disk/by-id/nvme-Amazon_Elastic_Block_Store_" + strings.Replace(vol, "-", "", 1)}}
	if got := s.disksOf(first); len(got) != 1 || got[0].ID != want.ID || got[0].GB != 10 || strings.Join(got[0].Links, " ") != strings.Join(want.Links, " ") {
		t.Errorf("%+v", got)
	}
	if out := strings.Join(strings.Fields(string(mustEC2(t, s, "Action=DescribeInstances&InstanceId.1="+first))), ""); !strings.Contains(out, "<deviceName>/dev/sdf</deviceName><ebs><volumeId>"+vol) {
		t.Error(out)
	}
	if out := string(mustEC2(t, s, "Action=DescribeVolumes&Filter.1.Name=attachment.instance-id&Filter.1.Value.1="+second)); strings.Contains(out, vol) {
		t.Error("a volume of another instance:", out)
	}

	// Larger while it is in use, and never smaller.
	if got := one("Action=ModifyVolume&Size=20&VolumeId="+vol, "modificationState"); got != "modifying" || s.disksOf(first)[0].GB != 20 {
		t.Error(got)
	}
	s.waitForStarts()
	if got := one("Action=DescribeVolumesModifications&VolumeId.1="+vol, "modificationState"); got != "completed" {
		t.Error(got)
	}
	refused("Action=ModifyVolume&Size=5&VolumeId="+vol, "InvalidParameterValue")

	if got := strings.Join(s.ec2Named(params{Values: url.Values{"InstanceId": {first}, "BlockDeviceMapping.1.DeviceName": {"/dev/sdf"}}}, "ModifyInstanceAttribute"), " "); !strings.HasSuffix(got, "volume/"+vol) {
		t.Error("setting what becomes of a volume is asked of", got)
	}

	// While the machine does not let go of it, nobody else gets it.
	broken.Store(true)
	mustEC2(t, s, "Action=DetachVolume&VolumeId="+vol)
	s.waitForStarts()
	if v := s.volume(vol); v.on() == nil || v.on().Status != "detaching" || v.Note == "" {
		t.Errorf("%+v", v)
	}
	refused(attach(second), "VolumeInUse")
	refused("Action=DeleteVolume&VolumeId="+vol, "VolumeInUse")
	broken.Store(false)
	mustEC2(t, s, "Action=DetachVolume&VolumeId="+vol)
	settled("available", "")
	broken.Store(true)
	mustEC2(t, s, attach(second))
	s.waitForStarts()
	if v := s.volume(vol); v.on() != nil || v.Status != "available" || v.Note == "" {
		t.Errorf("one that could not be plugged in: %+v", v)
	}
	broken.Store(false)
	mustEC2(t, s, attach(second))
	settled("in-use", second)
	mu.Lock()
	if plugged != 7 { // in, larger, out, out, in, back, in
		t.Error("the machines were changed", plugged, "times")
	}
	mu.Unlock()

	// It outlives an instance, unless it came with it.
	third := launched(t, s, "SubnetId="+sub+machine+"&BlockDeviceMapping.1.DeviceName=/dev/xvda&BlockDeviceMapping.1.Ebs.VolumeSize=30"+
		"&BlockDeviceMapping.2.DeviceName=/dev/sdb&BlockDeviceMapping.2.Ebs.VolumeSize=1&BlockDeviceMapping.2.Ebs.VolumeType=gp3")
	if len(s.volumesOn(third)) != 2 || len(s.disksOf(third)) != 1 || s.vms.Get(third).RootGB != 30 {
		t.Errorf("%+v", s.volumesOn(third))
	}
	mustEC2(t, s, "Action=ModifyInstanceAttribute&InstanceId="+third+"&BlockDeviceMapping.1.DeviceName=/dev/sdb&BlockDeviceMapping.1.Ebs.DeleteOnTermination=false")
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+second+"&InstanceId.2="+third)
	s.waitForStarts()
	settled("available", "")
	if left := list[volume](s, typeVolume); len(left) != 2 || left[0].Size+left[1].Size != 21 || left[0].on() != nil || left[1].on() != nil {
		t.Errorf("left: %+v", left)
	}

	// A container has it in name, and the volume says so.
	plain := launched(t, s, "SubnetId="+sub)
	mustEC2(t, s, attach(plain))
	s.waitForStarts()
	if v := s.volume(vol); !strings.Contains(v.Note, "in name only") || v.on().Status != "attached" {
		t.Errorf("%+v", v)
	}
	mustEC2(t, s, "Action=DetachVolume&VolumeId="+vol)
	s.waitForStarts()
	mustEC2(t, s, "Action=DeleteVolume&VolumeId="+vol)
	refused("Action=DescribeVolumes&VolumeId.1="+vol, "InvalidVolume.NotFound")

	for q, code := range map[string]string{
		"AvailabilityZone=" + az:                                     "MissingParameter",
		"AvailabilityZone=eu-west-1a&Size=1":                         "InvalidZone.NotFound",
		"AvailabilityZone=" + az + "&Size=1&VolumeType=io1&Iops=100": "InvalidParameterValue",
		"AvailabilityZone=" + az + "&Size=4&VolumeType=io1":          "MissingParameter",
		"AvailabilityZone=" + az + "&Size=1&VolumeType=floppy":       "UnknownVolumeType",
		"AvailabilityZone=" + az + "&Size=1&SnapshotId=snap-1":       "UnsupportedOperation",
		"AvailabilityZone=" + az + "&Size=1&MultiAttachEnabled=true": "UnsupportedOperation",
		"AvailabilityZone=" + az + "&Size=1&KmsKeyId=k":              "InvalidParameterDependency",
		"AvailabilityZone=" + az + "&Size=1&VolumeType=gp2&Iops=100": "InvalidParameterCombination",
		"AvailabilityZone=" + az + "&Size=1&Throughput=300":          "InvalidParameterCombination",
		"AvailabilityZone=" + az + "&Size=99999&VolumeType=gp3":      "InvalidParameterValue",
	} {
		refused("Action=CreateVolume&"+q, code)
	}
	far := one("Action=CreateVolume&Size=1&AvailabilityZone="+s.cfg.Region+"f", "volumeId")
	for q, code := range map[string]string{
		"Device=/dev/sdf&VolumeId=" + far:  "InvalidVolume.ZoneMismatch",
		"Device=../../x&VolumeId=" + far:   "InvalidVolume.ZoneMismatch",
		"VolumeId=" + far:                  "MissingParameter",
		"Device=/dev/sdf&VolumeId=vol-123": "InvalidVolume.NotFound",
	} {
		refused("Action=AttachVolume&InstanceId="+plain+"&"+q, code)
	}
	near := one("Action=CreateVolume&Size=1&AvailabilityZone="+az, "volumeId")
	for _, d := range []string{"/dev/xvda", "sda", "../sdf", "/dev/sd%20x", "/dev/sdf%0a", "/dev/"} {
		refused("Action=AttachVolume&InstanceId="+plain+"&VolumeId="+near+"&Device="+d, "InvalidParameterValue")
	}
	// Two names of one place.
	mustEC2(t, s, "Action=AttachVolume&Device=/dev/sdh&InstanceId="+plain+"&VolumeId="+near)
	other := one("Action=CreateVolume&Size=1&AvailabilityZone="+az, "volumeId")
	refused("Action=AttachVolume&Device=xvdh&InstanceId="+plain+"&VolumeId="+other, "InvalidParameterValue")
	refused("Action=RunInstances&ImageId=ami-1&MinCount=1&MaxCount=1&SubnetId="+sub+"&BlockDeviceMapping.1.DeviceName=/dev/sdh&BlockDeviceMapping.1.Ebs.VolumeSize=1&BlockDeviceMapping.2.DeviceName=/dev/xvdh&BlockDeviceMapping.2.Ebs.VolumeSize=1", "InvalidBlockDeviceMapping")
	s.waitForStarts()
}

// Nimbus stopped after it had said "attaching", and before it did it.
func TestARestartGivesAnInstanceItsVolumes(t *testing.T) {
	s, f := instanceServer(t)
	s.UseDocker(f) // a restart asks the clusters' one whether it answers
	f.ExecStreamFunc = func(string, []string, io.Reader, io.Writer, io.Writer) int { return 0 }
	s.vms.SetMachines(vmtest.Machines(t, f))
	f.Images["ubuntu:24.04"] = true
	sub := subnetIn(t, s, makeVPC(t, s, "10.0.0.0/16", "v"), "10.0.1.0/24")
	id := launched(t, s, "SubnetId="+sub+"&TagSpecification.1.ResourceType=instance&TagSpecification.1.Tag.1.Key=nimbus%3Avm&TagSpecification.1.Tag.1.Value=true")
	vol := field(t, mustEC2(t, s, "Action=CreateVolume&Size=4&AvailabilityZone="+s.liveInstance(id).Placement.AvailabilityZone), "volumeId")
	v := s.volume(vol)
	v.Status, v.Attachments = "in-use", []volumeAttachment{{VolumeID: vol, InstanceID: id, Device: "/dev/sdf", Status: "attaching"}}
	_ = s.saveVolume(v)
	before := vmtest.Laid(f, id)
	s.reattach(context.Background())
	s.waitForStarts()
	if vmtest.Laid(f, id) == before || s.volume(vol).on().Status != "attached" {
		t.Errorf("%+v", s.volume(vol))
	}
	s.store.Reset()
	if s.volume(vol) != nil || !vmtest.Emptied(f, vol) {
		t.Error("a reset left the volume, or what was on it")
	}
}

func TestAnInstanceFindsTheOthersByTheirPrivateNames(t *testing.T) {
	s, _ := instanceServer(t)
	vpc := makeVPC(t, s, "10.0.0.0/16", "v")
	sub := subnetIn(t, s, vpc, "10.0.1.0/24")
	one, two := launched(t, s, "SubnetId="+sub), launched(t, s, "SubnetId="+sub)
	launched(t, s, "SubnetId="+subnetIn(t, s, makeVPC(t, s, "10.9.0.0/16", "other"), "10.9.1.0/24"))
	i := s.liveInstance(two)
	names := s.networkOf(one).Names
	if short, _, _ := strings.Cut(i.PrivateDNS, "."); len(names) != 2 || strings.Join(names[i.PrivateIP], " ") != i.PrivateDNS+" "+short {
		t.Error(names)
	}
	mustEC2(t, s, "Action=ModifyVpcAttribute&EnableDnsSupport.Value=false&VpcId="+vpc)
	if names := s.networkOf(one).Names; len(names) != 0 {
		t.Error("a VPC without DNS support:", names)
	}
}
