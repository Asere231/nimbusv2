package aws

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// IAM groups: users who share policies.
//
// A group is no principal. No policy can name one and nobody signs as one; all
// it does is lend its members its policies, which callerForUser adds to their
// own. Who is in it is kept on the group.

// iamPath is what a path may be, or an entity could be given another's ARN.
var iamPath = regexp.MustCompile(`^/([\x21-\x7E]+/)?$`)

const typeGroup = "AWS::IAM::Group"

type iamGroup struct {
	Path       string `xml:"Path" json:"path"`
	GroupName  string `xml:"GroupName" json:"groupName"`
	GroupID    string `xml:"GroupId" json:"groupId"`
	Arn        string `xml:"Arn" json:"arn"`
	CreateDate string `xml:"CreateDate" json:"createDate"`

	Members  []string          `xml:"-" json:"members,omitempty"`
	Attached []attachedPolicy  `xml:"-" json:"attached,omitempty"`
	Inline   map[string]string `xml:"-" json:"inline,omitempty"`
}

func (s *Server) createGroup(w http.ResponseWriter, p params) *apiError {
	name, path := p.str("GroupName"), p.strOr("Path", "/")
	if !mfaName.MatchString(name) || !iamPath.MatchString(path) {
		return errorf(400, "ValidationError", "GroupName is required and holds letters, digits and _+=,.@- only, and Path begins and ends with a /")
	}
	if s.store.Exists(s.iamEntityARN("group", name)) {
		return errorf(409, "EntityAlreadyExists", "Group with name %s already exists.", name)
	}
	arn := s.iamARN("group", path, name)
	g := iamGroup{Path: path, GroupName: name, Arn: arn, GroupID: uniqueID("AGPA", arn), CreateDate: iamNow()}
	if aerr := s.saveIAM(typeGroup, "group", name, arn, g); aerr != nil {
		return aerr
	}
	writeMember(w, "CreateGroupResponse", "CreateGroupResult", "Group", g)
	return nil
}

func (s *Server) getGroup(w http.ResponseWriter, p params) *apiError {
	var g iamGroup
	if aerr := s.loadIAM("group", p.str("GroupName"), &g); aerr != nil {
		return aerr
	}
	type result struct {
		Group iamGroup
		Users []iamUser `xml:"Users>member"`
	}
	r := result{Group: g}
	for _, name := range g.Members {
		var u iamUser
		if s.loadIAM("user", name, &u) == nil {
			r.Users = append(r.Users, u)
		}
	}
	writeFlat(w, "GetGroupResponse", "GetGroupResult", r)
	return nil
}

func (s *Server) groupsOf(user string) []iamGroup {
	out := []iamGroup{}
	for _, g := range list[iamGroup](s, typeGroup) {
		if slices.Contains(g.Members, user) {
			out = append(out, g)
		}
	}
	return out
}

func (s *Server) listGroupsForUser(w http.ResponseWriter, p params) *apiError {
	var u iamUser
	if aerr := s.loadIAM("user", p.str("UserName"), &u); aerr != nil {
		return aerr
	}
	writeMembers(w, "ListGroupsForUserResponse", "ListGroupsForUserResult", "Groups", s.groupsOf(u.UserName))
	return nil
}

func (s *Server) changeMember(w http.ResponseWriter, p params, add bool) *apiError {
	group := p.str("GroupName")
	if aerr := s.loadIAM("group", group, new(iamGroup)); aerr != nil {
		return aerr
	}
	var u iamUser
	if aerr := s.loadIAM("user", p.str("UserName"), &u); aerr != nil {
		return aerr
	}
	user := u.UserName // not as the request spells it
	_ = updateTyped(s, s.iamEntityARN("group", group), func(g *iamGroup) {
		g.Members = slices.DeleteFunc(g.Members, func(m string) bool { return m == user })
		if add {
			g.Members = append(g.Members, user)
		}
	})
	writeIAMEmpty(w, map[bool]string{true: "AddUserToGroupResponse", false: "RemoveUserFromGroupResponse"}[add])
	return nil
}

// updateGroup gives a group another name or path, and so another ARN.
func (s *Server) updateGroup(w http.ResponseWriter, p params) *apiError {
	var g iamGroup
	if aerr := s.loadIAM("group", p.str("GroupName"), &g); aerr != nil {
		return aerr
	}
	old := g.Arn
	if name := p.str("NewGroupName"); name != "" && name != g.GroupName {
		if there := s.iamEntityARN("group", name); s.store.Exists(there) && !strings.EqualFold(there, old) {
			return errorf(409, "EntityAlreadyExists", "Group with name %s already exists.", name)
		}
		g.GroupName = name
	}
	g.Path = p.strOr("NewPath", g.Path)
	if !mfaName.MatchString(g.GroupName) || !iamPath.MatchString(g.Path) {
		return errorf(400, "ValidationError", "NewGroupName holds letters, digits and _+=,.@- only, and NewPath begins and ends with a /")
	}
	g.Arn = s.iamARN("group", g.Path, g.GroupName)
	if g.Arn != old {
		if aerr := s.saveIAM(typeGroup, "group", g.GroupName, g.Arn, g); aerr != nil {
			return aerr
		}
		if !strings.EqualFold(old, g.Arn) {
			_, _ = s.store.Delete(old)
		}
	}
	writeIAMEmpty(w, "UpdateGroupResponse")
	return nil
}

// groupDocuments are the policies a user has from the groups it is in.
func (s *Server) groupDocuments(user string) (docs []policyDocument) {
	for _, g := range s.groupsOf(user) {
		docs = append(docs, s.documentsFor(g.Arn, g.Inline, g.Attached)...)
	}
	return docs
}
