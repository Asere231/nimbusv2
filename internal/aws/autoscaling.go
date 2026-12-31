package aws

import (
	"encoding/json"
	"encoding/xml"
	"net/http"
	"slices"
	"strings"
	"time"
)

// EC2 Auto Scaling, as far as an EKS node group shows it: the group behind it,
// which DescribeNodegroup names, may be described. It is not a resource of its
// own here. It is read off the node group, whose size is changed through EKS.

type asgInstance struct {
	InstanceID       string `xml:"InstanceId"`
	InstanceType     string `xml:"InstanceType"`
	AvailabilityZone string `xml:"AvailabilityZone"`
	LifecycleState   string `xml:"LifecycleState"`
	HealthStatus     string `xml:"HealthStatus"`
	Protected        bool   `xml:"ProtectedFromScaleIn"`
}

type asgTag struct {
	Key        string `xml:"Key"`
	Value      string `xml:"Value"`
	ResourceID string `xml:"ResourceId"`
	Type       string `xml:"ResourceType"`
	Propagate  bool   `xml:"PropagateAtLaunch"`
}

type autoScalingGroup struct {
	Name      string        `xml:"AutoScalingGroupName"`
	ARN       string        `xml:"AutoScalingGroupARN"`
	Min       int           `xml:"MinSize"`
	Max       int           `xml:"MaxSize"`
	Desired   int           `xml:"DesiredCapacity"`
	Cooldown  int           `xml:"DefaultCooldown"`
	Zones     []string      `xml:"AvailabilityZones>member"`
	Check     string        `xml:"HealthCheckType"`
	Grace     int           `xml:"HealthCheckGracePeriod"`
	Instances []asgInstance `xml:"Instances>member"`
	Created   string        `xml:"CreatedTime"`
	Subnets   string        `xml:"VPCZoneIdentifier"`
	Tags      []asgTag      `xml:"Tags>member"`
}

func (s *Server) serveAutoScaling(w http.ResponseWriter, r *http.Request) string {
	p, err := readParams(r)
	if err != nil {
		writeError(w, "autoscaling", errorf(400, "MalformedInput", "reading the request: %v", err))
		return "malformed autoscaling request"
	}
	switch action := p.str("Action"); action {
	case "DescribeAutoScalingGroups":
		s.describeAutoScalingGroups(w, p)
	default:
		writeError(w, "autoscaling", errorf(400, "InvalidAction",
			"Nimbus describes the Auto Scaling groups behind EKS node groups and does nothing else of Auto Scaling (%s)", action))
		return "unimplemented autoscaling action " + action
	}
	return ""
}

func (s *Server) describeAutoScalingGroups(w http.ResponseWriter, p params) {
	wanted := p.list("AutoScalingGroupNames.member", "")
	groups := []autoScalingGroup{}
	for _, res := range s.store.List(nil) {
		if res.Type != typeEKSNodegroup {
			continue
		}
		var ng eksNodegroup
		if json.Unmarshal(res.Body, &ng) != nil || len(wanted) > 0 && !slices.Contains(wanted, ng.asgName()) {
			continue
		}
		g := autoScalingGroup{
			Name: ng.asgName(), Min: ng.ScalingConfig.MinSize, Max: ng.ScalingConfig.MaxSize, Desired: ng.ScalingConfig.DesiredSize,
			ARN: arn("autoscaling", s.cfg.Region, s.cfg.AccountID, "autoScalingGroup:"+strings.TrimPrefix(ng.asgName(), "eks-"+ng.NodegroupName+"-")+
				":autoScalingGroupName/"+ng.asgName()),
			Cooldown: 300, Check: "EC2", Grace: 15, Subnets: strings.Join(ng.Subnets, ","),
			Created: time.UnixMilli(int64(ng.CreatedAt * 1000)).UTC().Format(time.RFC3339),
		}
		for _, id := range ng.Subnets {
			if sn, err := load(s, id, &subnet{}); err == nil && !slices.Contains(g.Zones, sn.AvailabilityZone) {
				g.Zones = append(g.Zones, sn.AvailabilityZone)
			}
		}
		for _, t := range ng.nodeTags() {
			if !strings.HasPrefix(t.Key, "aws:") {
				g.Tags = append(g.Tags, asgTag{Key: t.Key, Value: t.Value, ResourceID: g.Name, Type: "auto-scaling-group", Propagate: true})
			}
		}
		for _, i := range s.liveNodes(ng.ClusterName) {
			if i.Node.Nodegroup == ng.NodegroupName {
				state := map[string]string{statePending: "Pending"}[i.State.Name]
				g.Instances = append(g.Instances, asgInstance{InstanceID: i.InstanceID, InstanceType: i.InstanceType,
					AvailabilityZone: i.Placement.AvailabilityZone, LifecycleState: orDefault(state, "InService"), HealthStatus: "Healthy"})
			}
		}
		slices.SortFunc(g.Instances, func(a, b asgInstance) int { return strings.Compare(a.InstanceID, b.InstanceID) })
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b autoScalingGroup) int { return strings.Compare(a.Name, b.Name) })
	writeXML(w, 200, struct {
		XMLName   xml.Name           `xml:"DescribeAutoScalingGroupsResponse"`
		Xmlns     string             `xml:"xmlns,attr"`
		Groups    []autoScalingGroup `xml:"DescribeAutoScalingGroupsResult>AutoScalingGroups>member"`
		RequestID string             `xml:"ResponseMetadata>RequestId"`
	}{Xmlns: namespaceFor("autoscaling"), Groups: groups, RequestID: requestID()})
}
