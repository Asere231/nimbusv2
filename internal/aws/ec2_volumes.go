package aws

import (
	"context"
	"encoding/xml"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/vm"
)

// EBS volumes (EC2 API reference: CreateVolume, AttachVolume, DetachVolume,
// DeleteVolume, ModifyVolume and Volume, read 2026-12-29).
//
// An instance that is a virtual machine really has them: a volume is plugged in
// while it runs, is there again after a stop, and goes to another instance with
// what was written to it. To one that is a container a volume is attached in name
// only, and the volume says so (nimbusNote).
//
// In the machine a volume is at the name it was attached by, /dev/sdf, and at
// /dev/xvdf and /dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_vol0..., which are
// what Amazon's own images have. It is a SCSI disk and not NVMe.
//
// Left out: snapshots, Multi-Attach, and any difference that a type, its IOPS or
// encryption would make. The disk an instance starts from is a volume only where
// the launch says something of it, and has the size it says there.

const typeVolume = "AWS::EC2::Volume"

type volumeAttachment struct {
	VolumeID   string `xml:"volumeId" json:"volumeId"`
	InstanceID string `xml:"instanceId" json:"instanceId"`
	Device     string `xml:"device" json:"device"`
	Status     string `xml:"status" json:"status"`
	AttachTime string `xml:"attachTime" json:"attachTime"`
	Delete     bool   `xml:"deleteOnTermination" json:"deleteOnTermination"`
}

type volume struct {
	VolumeID    string             `xml:"volumeId" json:"volumeId"`
	Size        int                `xml:"size" json:"size"`
	SnapshotID  string             `xml:"snapshotId" json:"snapshotId"`
	AZ          string             `xml:"availabilityZone" json:"availabilityZone"`
	Status      string             `xml:"status" json:"status"`
	CreateTime  string             `xml:"createTime" json:"createTime"`
	Attachments []volumeAttachment `xml:"attachmentSet>item" json:"attachmentSet"`
	TagSet      []tag              `xml:"tagSet>item" json:"tagSet"`
	Type        string             `xml:"volumeType" json:"volumeType"`
	Iops        int                `xml:"iops,omitempty" json:"iops,omitempty"`
	Throughput  int                `xml:"throughput,omitempty" json:"throughput,omitempty"`
	Encrypted   bool               `xml:"encrypted" json:"encrypted"`
	KmsKeyID    string             `xml:"kmsKeyId,omitempty" json:"kmsKeyId,omitempty"`
	MultiAttach bool               `xml:"multiAttachEnabled" json:"multiAttachEnabled"`

	Modified *volumeModification `xml:"-" json:"nimbusModification,omitempty"`
	Note     string              `xml:"-" json:"nimbusNote,omitempty"`
}

func (v *volume) id() string      { return v.VolumeID }
func (v *volume) tags() []tag     { return v.TagSet }
func (v *volume) setTags(t []tag) { v.TagSet = t }
func (v *volume) field(name string) ([]string, bool) {
	if part, ok := strings.CutPrefix(name, "attachment."); ok {
		var out []string
		for _, a := range v.Attachments {
			switch part {
			case "instance-id":
				out = append(out, a.InstanceID)
			case "device":
				out = append(out, a.Device)
			case "status":
				out = append(out, a.Status)
			case "attach-time":
				out = append(out, a.AttachTime)
			case "delete-on-termination":
				out = append(out, strconv.FormatBool(a.Delete))
			default:
				return nil, false
			}
		}
		return out, true
	}
	switch name {
	case "volume-id":
		return []string{v.VolumeID}, true
	case "availability-zone":
		return []string{v.AZ}, true
	case "status":
		return []string{v.Status}, true
	case "size":
		return []string{strconv.Itoa(v.Size)}, true
	case "volume-type":
		return []string{v.Type}, true
	case "encrypted":
		return []string{strconv.FormatBool(v.Encrypted)}, true
	case "snapshot-id":
		return []string{v.SnapshotID}, true
	case "create-time":
		return []string{v.CreateTime}, true
	case "multi-attach-enabled":
		return []string{strconv.FormatBool(v.MultiAttach)}, true
	}
	return nil, false
}

// on is what it is attached to, or nil.
func (v *volume) on() *volumeAttachment {
	if len(v.Attachments) == 0 {
		return nil
	}
	return &v.Attachments[0]
}

func (s *Server) saveVolume(v *volume) *apiError {
	if err := s.save(v, typeVolume, nameOf(v), s.accountARN()); err != nil {
		return errorf(500, "InternalError", "storing the volume: %v", err)
	}
	return nil
}

func (s *Server) volume(id string) *volume {
	if r, err := s.store.Get(id); err != nil || r.Type != typeVolume {
		return nil
	}
	v, err := load(s, id, &volume{})
	if err != nil {
		return nil
	}
	return v
}

// volumeSizes are the least and the most GiB of each type.
var volumeSizes = map[string][2]int{
	"gp2": {1, 16384}, "gp3": {1, 65536}, "gp3a": {1, 65536}, "io1": {4, 16384}, "io2": {4, 65536}, "io2a": {4, 65536},
	"st1": {125, 16384}, "sc1": {125, 16384}, "standard": {1, 1024},
}

// fill checks a volume's type, size and speed against each other and says what
// AWS says where the request did not.
func (v *volume) fill() *apiError {
	size, ok := volumeSizes[v.Type]
	if !ok {
		return errorf(400, "UnknownVolumeType", "Unsupported volume type '%s' for volume creation.", v.Type)
	}
	if v.Size < size[0] || v.Size > size[1] {
		return errorf(400, "InvalidParameterValue", "Volume of %dGiB is invalid for volume type %s; it must be from %d to %d GiB.", v.Size, v.Type, size[0], size[1])
	}
	io := strings.HasPrefix(v.Type, "io")
	gp3 := strings.HasPrefix(v.Type, "gp3")
	switch {
	case v.Type == "gp2":
		if v.Iops != 0 {
			return errorf(400, "InvalidParameterCombination", "The parameter iops is not supported for %s volumes.", v.Type)
		}
		v.Iops = min(max(3*v.Size, 100), 16000)
	case gp3 && v.Iops == 0:
		v.Iops = 3000
	case io && v.Iops == 0:
		return errorf(400, "MissingParameter", "The parameter iops must be specified for %s volumes.", v.Type)
	case !io && !gp3 && v.Iops != 0:
		return errorf(400, "InvalidParameterCombination", "The parameter iops is not supported for %s volumes.", v.Type)
	}
	if v.Throughput != 0 && !gp3 {
		return errorf(400, "InvalidParameterCombination", "The parameter throughput is not supported for %s volumes.", v.Type)
	}
	if gp3 && v.Throughput == 0 {
		v.Throughput = 125
	}
	return nil
}

func (s *Server) newVolume(p params, prefix, az string) (*volume, *apiError) {
	v := &volume{VolumeID: newID("vol"), AZ: az, Status: "available", CreateTime: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Type: p.strOr(prefix+"VolumeType", "gp2"), Size: p.intOr(prefix+"Size", p.intOr(prefix+"VolumeSize", 0)),
		Iops: p.intOr(prefix+"Iops", 0), Throughput: p.intOr(prefix+"Throughput", 0),
		Encrypted: isTrue(p.str(prefix + "Encrypted")), KmsKeyID: p.str(prefix + "KmsKeyId"), TagSet: readTagSpecifications(p, "volume")}
	if v.KmsKeyID != "" && !v.Encrypted {
		return nil, errorf(400, "InvalidParameterDependency", "The parameter KmsKeyId requires the parameter Encrypted to be set.")
	}
	if v.Encrypted && v.KmsKeyID == "" {
		k := stableID("aws/ebs"+s.cfg.AccountID, 32) // the key that every account has for this
		v.KmsKeyID = arn("kms", s.cfg.Region, s.cfg.AccountID, fmt.Sprintf("key/%s-%s-%s-%s-%s", k[:8], k[8:12], k[12:16], k[16:20], k[20:]))
	}
	return v, nil
}

var noSnapshots = map[string]string{"SnapshotId": "it has no snapshots", "OutpostArn": "it has no Outposts"}

func (s *Server) createVolume(w http.ResponseWriter, p params) *apiError {
	if aerr := refuseParams(p, noSnapshots); aerr != nil {
		return aerr
	}
	if isTrue(p.str("MultiAttachEnabled")) {
		return errorf(400, "UnsupportedOperation", "Nimbus attaches a volume to one instance at a time.")
	}
	az := p.str("AvailabilityZone")
	if id := p.str("AvailabilityZoneId"); az == "" && id != "" {
		return errorf(400, "UnsupportedOperation", "Nimbus takes AvailabilityZone, such as %sa, and not AvailabilityZoneId.", s.cfg.Region)
	}
	if az == "" {
		return missing("AvailabilityZone")
	}
	if !strings.HasPrefix(az, s.cfg.Region) || len(az) != len(s.cfg.Region)+1 {
		return errorf(400, "InvalidZone.NotFound", "The zone '%s' does not exist.", az)
	}
	if p.str("Size") == "" {
		return errorf(400, "MissingParameter", "The request must contain the parameter size or snapshotId")
	}
	v, aerr := s.newVolume(p, "", az)
	if aerr == nil {
		aerr = v.fill()
	}
	if aerr == nil {
		aerr = s.saveVolume(v)
	}
	if aerr != nil {
		return aerr
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name `xml:"CreateVolumeResponse"`
		Xmlns     string   `xml:"xmlns,attr"`
		RequestID string   `xml:"requestId"`
		volume
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), volume: *v})
	return nil
}

func (s *Server) describeVolumes(w http.ResponseWriter, p params) *apiError {
	ids, fs, out, have := p.list("VolumeId", ""), readFilters(p), []volume{}, map[string]bool{}
	for _, v := range list[volume](s, typeVolume) {
		have[v.VolumeID] = true
		if (len(ids) == 0 || contains(ids, v.VolumeID)) && matches(&v, fs) {
			out = append(out, v)
		}
	}
	for _, id := range ids {
		if !have[id] {
			return notFound(typeVolume, id)
		}
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name `xml:"DescribeVolumesResponse"`
		Xmlns     string   `xml:"xmlns,attr"`
		RequestID string   `xml:"requestId"`
		Volumes   []volume `xml:"volumeSet>item"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Volumes: out})
	return nil
}

func (s *Server) writeAttachment(w http.ResponseWriter, element string, a volumeAttachment) {
	writeXML(w, 200, struct {
		XMLName   xml.Name
		Xmlns     string `xml:"xmlns,attr"`
		RequestID string `xml:"requestId"`
		volumeAttachment
	}{XMLName: xml.Name{Local: element}, Xmlns: namespaceFor("ec2"), RequestID: requestID(), volumeAttachment: a})
}

// attachVolume and detachVolume answer with what is under way, as EC2 does, and
// finish it in the background. netMu is held.
func (s *Server) attachVolume(w http.ResponseWriter, p params) *apiError {
	for _, name := range []string{"Device", "InstanceId", "VolumeId"} {
		if p.str(name) == "" {
			return missing(name)
		}
	}
	id, device := p.str("InstanceId"), p.str("Device")
	v, i := s.volume(p.str("VolumeId")), s.liveInstance(id)
	switch {
	case v == nil:
		return notFound(typeVolume, p.str("VolumeId"))
	case i == nil:
		return notFound(typeInstance, id)
	case v.on() != nil:
		return errorf(400, "VolumeInUse", "%s is already attached to an instance", v.VolumeID)
	case i.Node != nil:
		return errorf(400, "UnsupportedOperation", "%s is a node of an EKS cluster, whose container has no block devices.", id)
	case i.State.Name != stateRunning && i.State.Name != stateStopped:
		return errorf(400, "IncorrectState", "Instance '%s' is not 'running' or 'stopped'.", id)
	case v.AZ != i.Placement.AvailabilityZone:
		return errorf(400, "InvalidVolume.ZoneMismatch", "The volume '%s' is not in the same availability zone as instance '%s'", v.VolumeID, id)
	case !plainDevice(device):
		return errorf(400, "InvalidParameterValue", "Value (%s) for parameter device is invalid. %s is not a valid EBS device name.", device, device)
	case isRootDevice(device) || s.volumeAt(id, device) != nil:
		return errorf(400, "InvalidParameterValue", "Invalid value '%s' for unixDevice. Attachment point %s is already in use", device, device)
	}
	a := volumeAttachment{VolumeID: v.VolumeID, InstanceID: id, Device: device, Status: "attaching", AttachTime: time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
	v.Attachments, v.Status, v.Note = []volumeAttachment{a}, "in-use", ""
	if aerr := s.saveVolume(v); aerr != nil {
		return aerr
	}
	s.background(func() { s.settleVolumes(id) })
	s.writeAttachment(w, "AttachVolumeResponse", a)
	return nil
}

func (s *Server) detachVolume(w http.ResponseWriter, p params) *apiError {
	if p.str("VolumeId") == "" {
		return missing("VolumeId")
	}
	v := s.volume(p.str("VolumeId"))
	if v == nil {
		return notFound(typeVolume, p.str("VolumeId"))
	}
	a := v.on()
	if a == nil || p.strOr("InstanceId", a.InstanceID) != a.InstanceID || p.strOr("Device", a.Device) != a.Device {
		return errorf(400, "IncorrectState", "Volume '%s' is in the 'available' state.", v.VolumeID)
	}
	if i := s.liveInstance(a.InstanceID); isRootDevice(a.Device) && i != nil && i.State.Name != stateStopped {
		return errorf(400, "OperationNotPermitted", "Unable to detach root volume '%s' from instance '%s'", v.VolumeID, a.InstanceID)
	} else if isRootDevice(a.Device) {
		return errorf(400, "UnsupportedOperation", "Nimbus cannot take the disk that %s starts from out of it.", a.InstanceID)
	}
	a.Status = "detaching"
	if aerr := s.saveVolume(v); aerr != nil {
		return aerr
	}
	id := a.InstanceID
	s.background(func() { s.settleVolumes(id) })
	s.writeAttachment(w, "DetachVolumeResponse", *a)
	return nil
}

func (s *Server) deleteVolume(w http.ResponseWriter, p params) *apiError {
	v := s.volume(p.str("VolumeId"))
	switch {
	case p.str("VolumeId") == "":
		return missing("VolumeId")
	case v == nil:
		return notFound(typeVolume, p.str("VolumeId"))
	case v.on() != nil:
		return errorf(400, "VolumeInUse", "Volume %s is currently attached to %s", v.VolumeID, v.on().InstanceID)
	}
	s.dropVolume(v.VolumeID)
	writeEmpty(w, "DeleteVolumeResponse")
	return nil
}

func (s *Server) dropVolume(id string) {
	_, _ = s.store.Delete(id)
	s.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := s.vms.DeleteDisk(ctx, id); err != nil {
			log.Printf("nimbus: what was on %s is still there: %v", id, err)
		}
	})
}

type volumeModification struct {
	VolumeID   string `xml:"volumeId" json:"volumeId"`
	State      string `xml:"modificationState" json:"modificationState"`
	Size       int    `xml:"targetSize" json:"targetSize"`
	Iops       int    `xml:"targetIops,omitempty" json:"targetIops,omitempty"`
	Type       string `xml:"targetVolumeType" json:"targetVolumeType"`
	Throughput int    `xml:"targetThroughput,omitempty" json:"targetThroughput,omitempty"`
	WasSize    int    `xml:"originalSize" json:"originalSize"`
	WasIops    int    `xml:"originalIops,omitempty" json:"originalIops,omitempty"`
	WasType    string `xml:"originalVolumeType" json:"originalVolumeType"`
	WasThrough int    `xml:"originalThroughput,omitempty" json:"originalThroughput,omitempty"`
	Progress   int    `xml:"progress" json:"progress"`
	Start      string `xml:"startTime" json:"startTime"`
	End        string `xml:"endTime,omitempty" json:"endTime,omitempty"`
}

// modifyVolume changes one that may be in use. A machine sees the new size in a moment;
// what is on the volume is larger only once somebody makes it so in there.
func (s *Server) modifyVolume(w http.ResponseWriter, p params) *apiError {
	v := s.volume(p.str("VolumeId"))
	if p.str("VolumeId") == "" {
		return missing("VolumeId")
	}
	if v == nil {
		return notFound(typeVolume, p.str("VolumeId"))
	}
	if isTrue(p.str("MultiAttachEnabled")) {
		return errorf(400, "UnsupportedOperation", "Nimbus attaches a volume to one instance at a time.")
	}
	was := *v
	v.Size, v.Type = p.intOr("Size", v.Size), p.strOr("VolumeType", v.Type)
	if v.Size < was.Size {
		return errorf(400, "InvalidParameterValue", "New size cannot be smaller than existing size")
	}
	a := v.on()
	if a != nil && isRootDevice(a.Device) && v.Size != was.Size {
		return errorf(400, "UnsupportedOperation", "Nimbus gives the disk that an instance starts from its size once, when the instance is launched.")
	}
	if v.Type != was.Type || v.Type == "gp2" {
		v.Iops, v.Throughput = 0, 0
	}
	v.Iops, v.Throughput = p.intOr("Iops", v.Iops), p.intOr("Throughput", v.Throughput)
	if aerr := v.fill(); aerr != nil {
		return aerr
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	v.Modified = &volumeModification{VolumeID: v.VolumeID, State: "completed", Size: v.Size, Iops: v.Iops, Type: v.Type, Throughput: v.Throughput,
		WasSize: was.Size, WasIops: was.Iops, WasType: was.Type, WasThrough: was.Throughput, Progress: 100, Start: now, End: now}
	if a != nil && v.Size != was.Size {
		v.Modified.State, v.Modified.Progress, v.Modified.End = "modifying", 0, ""
	}
	if aerr := s.saveVolume(v); aerr != nil {
		return aerr
	}
	if v.Modified.State != "completed" {
		s.background(func() { s.settleVolumes(a.InstanceID) })
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name            `xml:"ModifyVolumeResponse"`
		Xmlns     string              `xml:"xmlns,attr"`
		RequestID string              `xml:"requestId"`
		Modified  *volumeModification `xml:"volumeModification"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Modified: v.Modified})
	return nil
}

func (s *Server) describeVolumesModifications(w http.ResponseWriter, p params) *apiError {
	ids, out := p.list("VolumeId", ""), []volumeModification{}
	for _, v := range list[volume](s, typeVolume) {
		if v.Modified != nil && (len(ids) == 0 || contains(ids, v.VolumeID)) {
			out = append(out, *v.Modified)
		}
	}
	if len(ids) == 1 && len(out) == 0 {
		return errorf(400, "InvalidVolumeModification.NotFound", "Modification for volume '%s' does not exist.", ids[0])
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name             `xml:"DescribeVolumesModificationsResponse"`
		Xmlns     string               `xml:"xmlns,attr"`
		RequestID string               `xml:"requestId"`
		Modified  []volumeModification `xml:"volumeModificationSet>item"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Modified: out})
	return nil
}

// --- what an instance has --------------------------------------------------

// plainDevice is whether a name can be a device of an instance: /dev/sdf, xvdba.
func plainDevice(d string) bool {
	d = strings.TrimPrefix(d, "/dev/")
	rest, ok := strings.CutPrefix(d, "sd")
	if !ok {
		rest, ok = strings.CutPrefix(d, "xvd")
	}
	return ok && rest != "" && len(rest) < 4 && strings.Trim(rest, "abcdefghijklmnopqrstuvwxyz0123456789") == ""
}

func isRootDevice(d string) bool {
	return contains([]string{"a", "a1"}, place(d))
}

func (s *Server) volumesOn(instanceID string) (out []volume) {
	for _, v := range list[volume](s, typeVolume) {
		if a := v.on(); a != nil && a.InstanceID == instanceID {
			out = append(out, v)
		}
	}
	return out
}

// place is what two names of one device have in common: /dev/sdf and xvdf.
func place(device string) string {
	d := strings.TrimPrefix(device, "/dev/")
	return strings.TrimPrefix(strings.TrimPrefix(d, "xvd"), "sd")
}

func (s *Server) volumeAt(instanceID, device string) *volume {
	for _, v := range s.volumesOn(instanceID) {
		if place(v.on().Device) == place(device) {
			return &v
		}
	}
	return nil
}

// disksOf is what the engine is to give a machine now.
func (s *Server) disksOf(instanceID string) (out []vm.Disk) {
	for _, v := range s.volumesOn(instanceID) {
		a := v.on()
		if a.Status == "detaching" || isRootDevice(a.Device) {
			continue
		}
		letter := place(a.Device)
		out = append(out, vm.Disk{ID: v.VolumeID, GB: v.Size, Links: []string{"sd" + letter, "xvd" + letter,
			"disk/by-id/nvme-Amazon_Elastic_Block_Store_" + strings.ReplaceAll(v.VolumeID, "-", "")}})
	}
	return out
}

// settleVolumes carries out what is under way on an instance and then says that it
// is done.
func (s *Server) settleVolumes(instanceID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	under, larger := map[string]string{}, map[string]int{} // before the engine reads what is wanted
	for _, v := range s.volumesOn(instanceID) {
		under[v.VolumeID], larger[v.VolumeID] = v.on().Status, v.Size
	}
	err := s.vms.SettleDisks(ctx, instanceID)
	if err != nil {
		log.Printf("nimbus: %v", err)
	}
	undo := false
	s.netMu.Lock()
	for _, v := range s.volumesOn(instanceID) {
		a, changed := v.on(), false
		if m := v.Modified; m != nil && m.State == "modifying" && v.Size == larger[v.VolumeID] {
			changed, m.State, m.Progress, m.End = true, "completed", 100, time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			if err != nil {
				m.State = "failed"
			}
		}
		switch {
		case a.Status != under[v.VolumeID] || a.Status == "attached":
		case err == nil && a.Status == "detaching":
			changed, v.Attachments, v.Status, v.Note = true, nil, "available", ""
		case err == nil:
			changed, a.Status, v.Note = true, "attached", s.vms.DiskNote(instanceID)
		case a.Status == "detaching":
			// The machine has it still, and nobody else may until it lets go. It
			// is tried again when somebody asks again, and by a restart.
			changed, v.Note = true, err.Error()
		default:
			undo, changed, v.Attachments, v.Status, v.Note = true, true, nil, "available", err.Error()
		}
		if changed {
			_ = s.saveVolume(&v)
		}
	}
	s.netMu.Unlock()
	if undo {
		_ = s.vms.SettleDisks(ctx, instanceID)
	}
}

// finishVolumes is for a restart: what was under way when Nimbus stopped.
func (s *Server) finishVolumes() {
	on := map[string]bool{}
	for _, v := range list[volume](s, typeVolume) {
		if a := v.on(); a != nil && !on[a.InstanceID] {
			on[a.InstanceID] = true
			s.background(func() { s.settleVolumes(a.InstanceID) })
		}
	}
}

// leaveVolumes is what a terminated instance does with its volumes. netMu is held.
func (s *Server) leaveVolumes(instanceID string) {
	for _, v := range s.volumesOn(instanceID) {
		if v.on().Delete {
			s.dropVolume(v.VolumeID)
			continue
		}
		v.Attachments, v.Status, v.Note = nil, "available", ""
		_ = s.saveVolume(&v)
	}
}

// launchVolumes are those that RunInstances names, not stored yet, and the size of
// the disk to start from, or 0. The attachment lacks the instance.
func (s *Server) launchVolumes(p params, az string) (out []volume, rootGB int, aerr *apiError) {
	seen := map[string]bool{}
	for n := 1; p.str(fmt.Sprintf("BlockDeviceMapping.%d.DeviceName", n)) != ""; n++ {
		at := fmt.Sprintf("BlockDeviceMapping.%d.", n)
		device := p.str(at + "DeviceName")
		if p.str(at+"VirtualName") != "" || p.Has(at+"NoDevice") {
			continue // an instance store, which no type here has, or nothing
		}
		root := isRootDevice(device)
		if !root && !plainDevice(device) || seen[place(device)] || root && rootGB != 0 {
			return nil, 0, errorf(400, "InvalidBlockDeviceMapping", "The device '%s' is used in more than one block-device mapping, or is no device name.", device)
		}
		seen[place(device)] = true
		if aerr := refuseParams(p, map[string]string{at + "Ebs.SnapshotId": "it has no snapshots"}); aerr != nil {
			return nil, 0, aerr
		}
		v, aerr := s.newVolume(p, at+"Ebs.", az)
		if aerr != nil {
			return nil, 0, aerr
		}
		if v.Size == 0 {
			if !root {
				return nil, 0, errorf(400, "MissingParameter", "The request must contain the parameter size or snapshotId")
			}
			v.Size = 8
		}
		if aerr := v.fill(); aerr != nil {
			return nil, 0, aerr
		}
		if root {
			rootGB = v.Size
		}
		v.Status = "in-use"
		v.Attachments = []volumeAttachment{{VolumeID: v.VolumeID, Device: device, Status: "attached",
			AttachTime: v.CreateTime, Delete: p.strOr(at+"Ebs.DeleteOnTermination", "true") == "true"}}
		out = append(out, *v)
	}
	return out, rootGB, nil
}

type blockDevice struct {
	Device string `xml:"deviceName"`
	Ebs    struct {
		VolumeID   string `xml:"volumeId"`
		Status     string `xml:"status"`
		AttachTime string `xml:"attachTime"`
		Delete     bool   `xml:"deleteOnTermination"`
	} `xml:"ebs"`
}

func (s *Server) blockDevices(instanceID string) (out []blockDevice) {
	for _, v := range s.volumesOn(instanceID) {
		a := v.on()
		d := blockDevice{Device: a.Device}
		d.Ebs.VolumeID, d.Ebs.Status, d.Ebs.AttachTime, d.Ebs.Delete = v.VolumeID, a.Status, a.AttachTime, a.Delete
		out = append(out, d)
	}
	return out
}

// setDeleteOnTermination is the one thing of its volumes that
// ModifyInstanceAttribute changes. It says whether the request was about that.
func (s *Server) setDeleteOnTermination(p params, instanceID string) (bool, *apiError) {
	n := 1
	for ; p.str(fmt.Sprintf("BlockDeviceMapping.%d.DeviceName", n)) != ""; n++ {
		device := p.str(fmt.Sprintf("BlockDeviceMapping.%d.DeviceName", n))
		v := s.volumeAt(instanceID, device)
		if v == nil {
			return true, errorf(400, "InvalidInstanceAttributeValue", "No device is currently mapped at %s", device)
		}
		v.on().Delete = isTrue(p.str(fmt.Sprintf("BlockDeviceMapping.%d.Ebs.DeleteOnTermination", n)))
		if aerr := s.saveVolume(v); aerr != nil {
			return true, aerr
		}
	}
	return n > 1, nil
}

// describeImages answers for images that are asked about by id, which is how a
// client finds out what the disk to start from is called. There is no catalogue:
// an id says nothing here (ec2_instance.go).
func (s *Server) describeImages(w http.ResponseWriter, p params) *apiError {
	ids := p.list("ImageId", "")
	if len(ids) == 0 {
		return errorf(400, "UnsupportedOperation", "Nimbus has no catalogue of images. Any image id will do for an instance, and the tag nimbus:image says what it runs.")
	}
	type image struct {
		ID         string `xml:"imageId"`
		State      string `xml:"imageState"`
		Owner      string `xml:"imageOwnerId"`
		Public     bool   `xml:"isPublic"`
		Arch       string `xml:"architecture"`
		Type       string `xml:"imageType"`
		Name       string `xml:"name"`
		RootType   string `xml:"rootDeviceType"`
		RootDevice string `xml:"rootDeviceName"`
		Virt       string `xml:"virtualizationType"`
		Hypervisor string `xml:"hypervisor"`
		Devices    []struct {
			Device string `xml:"deviceName"`
			Size   int    `xml:"ebs>volumeSize"`
			Type   string `xml:"ebs>volumeType"`
			Delete bool   `xml:"ebs>deleteOnTermination"`
		} `xml:"blockDeviceMapping>item"`
	}
	var out []image
	for _, id := range ids {
		i := image{ID: id, State: "available", Owner: s.cfg.AccountID, Public: true, Arch: "x86_64", Type: "machine", Name: id,
			RootType: "ebs", RootDevice: "/dev/xvda", Virt: "hvm", Hypervisor: "xen"}
		i.Devices = append(i.Devices, struct {
			Device string `xml:"deviceName"`
			Size   int    `xml:"ebs>volumeSize"`
			Type   string `xml:"ebs>volumeType"`
			Delete bool   `xml:"ebs>deleteOnTermination"`
		}{"/dev/xvda", 8, "gp3", true})
		out = append(out, i)
	}
	writeXML(w, 200, struct {
		XMLName   xml.Name `xml:"DescribeImagesResponse"`
		Xmlns     string   `xml:"xmlns,attr"`
		RequestID string   `xml:"requestId"`
		Images    []image  `xml:"imagesSet>item"`
	}{Xmlns: namespaceFor("ec2"), RequestID: requestID(), Images: out})
	return nil
}
