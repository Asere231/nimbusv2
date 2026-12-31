package aws

import (
	"encoding/base64"
	"net/http"
	"strings"
)

// ModifyInstanceAttribute changes one thing about an instance that is there
// (EC2 API reference, read 2026-12-27). The provider sends one call for each
// argument that changed: for a new instance_type it stops the instance, sends
// this, and starts it again, and that start gives the container its new size.
//
// Either `Attribute=instanceType&Value=x` or `InstanceType.Value=x`: aws-cli can
// send both forms and the provider sends the second.

// instanceAttributes are those Nimbus changes: the parameter's name, and
// whether the instance has to be off for it, as "The instance must be stopped"
// says there.
var instanceAttributes = []struct {
	param string
	off   bool
	set   func(i *instance, v string)
}{
	{"InstanceType", true, func(i *instance, v string) { i.InstanceType = v }},
	{"UserData", true, func(i *instance, v string) { i.UserData = anyText(v) }},
	{"EbsOptimized", true, func(i *instance, v string) { i.EbsOptimized = isTrue(v) }},
	{"EnaSupport", true, func(i *instance, v string) { i.EnaSupport = isTrue(v) }},
	{"SourceDestCheck", false, func(i *instance, v string) { i.SourceDestCheck = isTrue(v) }},
	{"DisableApiTermination", false, func(i *instance, v string) { i.KeepAlive = isTrue(v) }},
	{"DisableApiStop", false, func(i *instance, v string) { i.KeepRunning = isTrue(v) }},
	{"InstanceInitiatedShutdownBehavior", false, func(i *instance, v string) { i.OnShutdown = v }},
}

// checkUserData keeps to EC2's limit: 16 KB, counted before the base64.
func checkUserData(raw string) *apiError {
	if len(raw) > 16<<10 {
		return errorf(400, "InvalidParameterValue", "User data is limited to 16384 bytes")
	}
	return nil
}

func isTrue(v string) bool { return strings.EqualFold(v, "true") }

func (s *Server) modifyInstanceAttribute(w http.ResponseWriter, p params) *apiError {
	id := p.str("InstanceId")
	i := s.liveInstance(id)
	if i == nil {
		return notFound(typeInstance, id)
	}
	if about, aerr := s.setDeleteOnTermination(p, id); about {
		if aerr == nil {
			writeEmpty(w, "ModifyInstanceAttributeResponse")
		}
		return aerr
	}
	var changes []func(*instance)
	groups := p.list("GroupId", "")
	for _, g := range groups {
		if aerr := s.groupFor(g, i.VpcID); aerr != nil {
			return aerr
		}
	}
	if len(groups) > 0 {
		changes = append(changes, func(i *instance) {
			i.Groups = nil
			for _, g := range groups {
				i.Groups = append(i.Groups, groupRef{GroupID: g})
			}
		})
	}
	for _, a := range instanceAttributes {
		v, said := p.Values[a.param+".Value"]
		if strings.EqualFold(p.str("Attribute"), a.param) {
			v, said = p.Values["Value"]
		}
		if !said {
			if _, said = p.Values[a.param]; !said { // an empty structure, which clears the user data
				continue
			}
		}
		value := ""
		if len(v) > 0 {
			value = v[0]
		}
		if a.param == "UserData" {
			raw, err := base64.StdEncoding.DecodeString(value)
			if err != nil {
				return errorf(400, "InvalidParameterValue", "The user data is not base64")
			}
			value = string(raw)
			if aerr := checkUserData(value); aerr != nil {
				return aerr
			}
		} else if value == "" {
			return errorf(400, "InvalidParameterValue", "%s has no value", a.param)
		}
		if a.off && i.State.Name != stateStopped {
			return errorf(400, "IncorrectInstanceState", "The instance '%s' is not in the 'stopped' state.", id)
		}
		changes = append(changes, func(i *instance) { a.set(i, value) })
	}
	switch {
	case len(changes) == 0:
		return errorf(400, "InvalidParameterCombination", "Nimbus changes an instance's type, user data, groups, source/destination check, "+
			"protection from the API, shutdown behaviour, and EBS and ENA flags. The request names none of them.")
	case len(changes) > 1:
		return errorf(400, "InvalidParameterCombination", "Fields for multiple attribute types specified")
	}
	err := updateTyped(s, id, changes[0])
	if err != nil {
		return errorf(500, "InternalError", "storing the instance: %v", err)
	}
	writeEmpty(w, "ModifyInstanceAttributeResponse")
	return nil
}

// protected refuses a stop or an end that an instance was made to refuse. The
// console and the API both keep to it; nothing inside the instance does.
func (i *instance) protected(action string) *apiError {
	verb, attribute := "terminated", "disableApiTermination"
	switch {
	case action == "TerminateInstances" && i.KeepAlive:
	case action == "StopInstances" && i.KeepRunning:
		verb, attribute = "stopped", "disableApiStop"
	default:
		return nil
	}
	return errorf(400, "OperationNotPermitted", "The instance '%s' may not be %s. Modify its '%s' instance attribute and try again.",
		i.InstanceID, verb, attribute)
}
