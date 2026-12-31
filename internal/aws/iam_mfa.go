package aws

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
)

// Multi-factor authentication: a virtual device and its six digits.
//
// The device is a secret that AWS makes and gives out once, and the code is
// RFC 6238's: HMAC-SHA1 over the number of the half minute, cut to six digits.
// So any authenticator app works with it, and so does a line of script.
//
// A code never travels with an ordinary request. A user trades it, at
// GetSessionToken or AssumeRole, for credentials that say when it was given,
// which is what aws:MultiFactorAuthPresent and aws:MultiFactorAuthAge ask.
//
// Left out: the QR code picture (QRCodePNG), because the seed can be typed;
// hardware and text message devices; and FIDO keys.

const typeMFADevice = "AWS::IAM::VirtualMFADevice"

// mfaDevice is one. Its seed is in the resource's Secrets, which no read shows.
type mfaDevice struct {
	SerialNumber string   `xml:"SerialNumber" json:"serialNumber"`
	EnableDate   string   `xml:"EnableDate,omitempty" json:"enableDate,omitempty"`
	UserName     string   `xml:"-" json:"userName,omitempty"`
	Tags         []iamTag `xml:"Tags>member,omitempty" json:"tags,omitempty"`
	// LastStep is the half minute of the last code taken: each counts once.
	// Drift is how far the device's clock is from this one, in half minutes.
	LastStep int64 `xml:"-" json:"nimbusLastStep,omitempty"`
	Drift    int64 `xml:"-" json:"nimbusDrift,omitempty"`
}

const (
	totpStep  = 30
	mfaSeed   = "seed"
	seedBytes = 32
	// A code is taken from the half minute it is for and the one on either side.
	totpSkew = 1
	// Two codes in a row, as Enable and Resync ask for, find a clock that is
	// further out: AWS gives no figure, and this is ten minutes.
	syncSkew = 20
)

var mfaName = regexp.MustCompile(`^[\w+=,.@-]+$`)

func totp(seed []byte, step int64) string {
	mac := hmac.New(sha1.New, seed)
	_ = binary.Write(mac, binary.BigEndian, step)
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 0xf
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[at:])&0x7fffffff%1_000_000)
}

func sameCode(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// loadMFA finds a device by its serial number, which is its ARN.
func (s *Server) loadMFA(serial string) (*mfaDevice, []byte, *apiError) {
	res, err := s.store.Get(serial)
	var d mfaDevice
	if err != nil || res.Type != typeMFADevice || json.Unmarshal(res.Body, &d) != nil {
		return nil, nil, errorf(404, "NoSuchEntity", "VirtualMFADevice with serial number %s does not exist.", serial)
	}
	seed, _ := base32.StdEncoding.DecodeString(res.Secrets[mfaSeed])
	return &d, seed, nil
}

var errMFACode = errors.New("mfa code")

// takeCode checks a code of a user's device and, when use is set, uses it up.
func (s *Server) takeCode(serial, user, code string, now time.Time, use bool) bool {
	d, seed, aerr := s.loadMFA(serial)
	if aerr != nil || user == "" || d.UserName != user || d.EnableDate == "" || len(seed) == 0 {
		return false
	}
	matching := func(d *mfaDevice) int64 {
		at := now.Unix()/totpStep + d.Drift
		for step := at - totpSkew; step <= at+totpSkew; step++ {
			if step > d.LastStep && sameCode(totp(seed, step), code) {
				return step
			}
		}
		return 0
	}
	if !use {
		return matching(d) != 0
	}
	// Under the store's lock: of two requests with one code, one is right.
	return s.store.Update(serial, func(body map[string]any) error {
		raw, _ := json.Marshal(body)
		var d mfaDevice
		_ = json.Unmarshal(raw, &d)
		step := matching(&d)
		if step == 0 || d.UserName != user {
			return errMFACode
		}
		body["nimbusLastStep"] = step
		return nil
	}) == nil
}

func (s *Server) createVirtualMFADevice(w http.ResponseWriter, p params) *apiError {
	name, path := p.str("VirtualMFADeviceName"), p.strOr("Path", "/")
	if !mfaName.MatchString(name) || !iamPath.MatchString(path) {
		return errorf(400, "ValidationError", "VirtualMFADeviceName is required, and may hold letters, digits and _+=,.@- only")
	}
	d := mfaDevice{SerialNumber: s.iamARN("mfa", path, name), Tags: readIAMTags(p)}
	if s.store.Exists(d.SerialNumber) {
		return errorf(409, "EntityAlreadyExists", "MFADevice entity at the same path and name already exists.")
	}
	seed := make([]byte, seedBytes)
	if _, err := rand.Read(seed); err != nil {
		return errorf(500, "ServiceFailure", "%v", err)
	}
	text := strings.TrimRight(base32.StdEncoding.EncodeToString(seed[:seedBytes/5*5]), "=")
	body, _ := json.Marshal(d)
	s.store.Put(&core.Resource{Cloud: "aws", ID: d.SerialNumber, Type: typeMFADevice, Name: name,
		ParentID: s.accountARN(), Backing: "modelled", Body: body, Secrets: map[string]string{mfaSeed: text}})
	type created struct { // encoding/xml wants a name

		SerialNumber string
		// A blob, so base64, of a text that is base32 itself.
		Base32StringSeed string
		Tags             []iamTag `xml:"Tags>member,omitempty"`
	}
	writeMember(w, "CreateVirtualMFADeviceResponse", "CreateVirtualMFADeviceResult", "VirtualMFADevice", created{d.SerialNumber, base64.StdEncoding.EncodeToString([]byte(text)), d.Tags})
	return nil
}

// syncMFA is Enable and Resync: two codes, one after the other, show that the
// caller has the device and how far its clock is out.
func (s *Server) syncMFA(w http.ResponseWriter, p params, enable bool) *apiError {
	serial := p.str("SerialNumber")
	var user iamUser
	if aerr := s.loadIAM("user", p.str("UserName"), &user); aerr != nil {
		return aerr
	}
	name := user.UserName
	d, seed, aerr := s.loadMFA(serial)
	if aerr != nil {
		return aerr
	}
	switch {
	case enable && d.UserName != "":
		return errorf(409, "EntityAlreadyExists", "MFA Device is already in use.")
	case !enable && d.UserName != name:
		return errorf(404, "NoSuchEntity", "MFA Device invalid for user.")
	}
	now := time.Now().Unix() / totpStep
	for step := now - syncSkew; step <= now+syncSkew; step++ {
		if !sameCode(totp(seed, step), p.str("AuthenticationCode1")) || !sameCode(totp(seed, step+1), p.str("AuthenticationCode2")) {
			continue
		}
		if step+1 <= d.LastStep {
			break // both were given before
		}
		err := s.store.Update(serial, func(body map[string]any) error {
			if have, _ := body["userName"].(string); have != d.UserName {
				return errMFACode
			}
			body["userName"], body["nimbusLastStep"], body["nimbusDrift"] = name, step+1, 0
			// A code from just now is no sign of a wrong clock.
			if off := step + 1 - now; off > totpSkew || off < -totpSkew {
				body["nimbusDrift"] = off
			}
			if enable {
				body["enableDate"] = iamNow()
			}
			return nil
		})
		if err != nil {
			return errorf(409, "EntityAlreadyExists", "MFA Device is already in use.")
		}
		writeIAMEmpty(w, map[bool]string{true: "EnableMFADeviceResponse", false: "ResyncMFADeviceResponse"}[enable])
		return nil
	}
	return errorf(403, "InvalidAuthenticationCode", "Authentication code for device is not valid.")
}

func (s *Server) deactivateMFADevice(w http.ResponseWriter, r *http.Request, p params) *apiError {
	name, serial := s.userNamed(r, p), p.str("SerialNumber")
	d, _, aerr := s.loadMFA(serial)
	if aerr != nil {
		return aerr
	}
	if name == "" || d.UserName != name {
		return errorf(404, "NoSuchEntity", "MFA Device invalid for user.")
	}
	_ = s.store.Update(serial, func(body map[string]any) error {
		delete(body, "userName")
		delete(body, "enableDate")
		return nil
	})
	writeIAMEmpty(w, "DeactivateMFADeviceResponse")
	return nil
}

func (s *Server) deleteVirtualMFADevice(w http.ResponseWriter, p params) *apiError {
	d, _, aerr := s.loadMFA(p.str("SerialNumber"))
	if aerr != nil {
		return aerr
	}
	if d.UserName != "" {
		return errorf(409, "DeleteConflict", "MFA VirtualDevice in use. Must deactivate first.")
	}
	_, _ = s.store.Delete(d.SerialNumber)
	writeIAMEmpty(w, "DeleteVirtualMFADeviceResponse")
	return nil
}

// mfaListed is a device in the two lists and GetMFADevice, which show different
// halves of it.
type mfaListed struct {
	UserName     string `xml:"UserName,omitempty"`
	SerialNumber string
	EnableDate   string   `xml:"EnableDate,omitempty"`
	User         *iamUser `xml:"User,omitempty"`
}

func (s *Server) listMFADevices(w http.ResponseWriter, r *http.Request, p params) *apiError {
	name := s.userNamed(r, p)
	var user iamUser
	if aerr := s.loadIAM("user", name, &user); aerr != nil {
		return aerr
	}
	out := []mfaListed{}
	for _, d := range s.devicesOf(name) {
		out = append(out, mfaListed{UserName: name, SerialNumber: d.SerialNumber, EnableDate: d.EnableDate})
	}
	writeMembers(w, "ListMFADevicesResponse", "ListMFADevicesResult", "MFADevices", out)
	return nil
}

func (s *Server) devicesOf(user string) (out []*mfaDevice) {
	for _, d := range list[mfaDevice](s, typeMFADevice) {
		if user != "" && d.UserName == user {
			out = append(out, &d)
		}
	}
	return out
}

func (s *Server) listVirtualMFADevices(w http.ResponseWriter, p params) *apiError {
	status := p.strOr("AssignmentStatus", "Any")
	if !slices.Contains([]string{"Any", "Assigned", "Unassigned"}, status) {
		return errorf(400, "ValidationError", "AssignmentStatus is Any, Assigned or Unassigned")
	}
	out := []mfaListed{}
	for _, d := range list[mfaDevice](s, typeMFADevice) {
		if status != "Any" && (status == "Assigned") != (d.UserName != "") {
			continue
		}
		l := mfaListed{SerialNumber: d.SerialNumber, EnableDate: d.EnableDate}
		var user iamUser
		if d.UserName != "" && s.loadIAM("user", d.UserName, &user) == nil {
			l.User = &user
		}
		out = append(out, l)
	}
	writeMembers(w, "ListVirtualMFADevicesResponse", "ListVirtualMFADevicesResult", "VirtualMFADevices", out)
	return nil
}

func (s *Server) getMFADevice(w http.ResponseWriter, p params) *apiError {
	d, _, aerr := s.loadMFA(p.str("SerialNumber"))
	if aerr != nil {
		return aerr
	}
	if want := p.str("UserName"); want != "" && want != d.UserName {
		return errorf(404, "NoSuchEntity", "MFA Device invalid for user.")
	}
	writeFlat(w, "GetMFADeviceResponse", "GetMFADeviceResult", mfaListed{UserName: d.UserName, SerialNumber: d.SerialNumber, EnableDate: d.EnableDate})
	return nil
}

func (s *Server) tagMFADevice(w http.ResponseWriter, p params, add bool) *apiError {
	serial := p.str("SerialNumber")
	if _, _, aerr := s.loadMFA(serial); aerr != nil {
		return aerr
	}
	incoming := readIAMTags(p)
	for _, key := range p.list("TagKeys.member", "") {
		incoming = append(incoming, iamTag{Key: key})
	}
	_ = s.store.Update(serial, func(body map[string]any) error {
		body["tags"] = encodeIAMTags(mergeIAMTags(decodeIAMTags(body["tags"]), incoming, add))
		return nil
	})
	writeIAMEmpty(w, map[bool]string{true: "TagMFADeviceResponse", false: "UntagMFADeviceResponse"}[add])
	return nil
}

func (s *Server) listMFADeviceTags(w http.ResponseWriter, p params) *apiError {
	d, _, aerr := s.loadMFA(p.str("SerialNumber"))
	if aerr != nil {
		return aerr
	}
	writeMembers(w, "ListMFADeviceTagsResponse", "ListMFADeviceTagsResult", "Tags", d.Tags)
	return nil
}

// userNamed is the user a request is about: the one it names, by the name the
// user was made with, or the caller.
func (s *Server) userNamed(r *http.Request, p params) string {
	if name := p.str("UserName"); name != "" {
		var u iamUser
		if s.loadIAM("user", name, &u) == nil {
			return u.UserName
		}
		return name
	}
	if c := s.resolveCaller(r, "iam"); c.Principal.Kind == "user" {
		return c.Principal.Name
	}
	return ""
}

// --- access keys -----------------------------------------------------------

// accessKeyPrefix begins every key Nimbus gives a user. AWS's begin with AKIA
// and sixteen characters follow; some of them being fixed is what tells a key
// that has been deleted here from one of somebody's own, which is the account's
// root as every other unknown key is.
const accessKeyPrefix = "AKIANIMBUS"

type accessKey struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	CreateDate string `json:"createDate"`
}

type accessKeyListed struct {
	UserName        string
	AccessKeyID     string `xml:"AccessKeyId"`
	Status          string
	SecretAccessKey string `xml:"SecretAccessKey,omitempty"`
	CreateDate      string
}

// changeKeys edits a user's keys under the store's lock.
func (s *Server) changeKeys(user string, change func([]accessKey) ([]accessKey, *apiError)) *apiError {
	var aerr *apiError
	err := s.store.Update(s.iamEntityARN("user", user), func(body map[string]any) error {
		raw, _ := json.Marshal(body["accessKeys"])
		var keys []accessKey
		_ = json.Unmarshal(raw, &keys)
		if keys, aerr = change(keys); aerr != nil {
			return errMFACode
		}
		body["accessKeys"] = keys
		return nil
	})
	if aerr == nil && err != nil {
		return noSuchEntity("user", user)
	}
	return aerr
}

func (s *Server) createAccessKey(w http.ResponseWriter, r *http.Request, p params) *apiError {
	name := s.userNamed(r, p)
	if name == "" {
		return errorf(400, "ValidationError", "UserName is required: Nimbus makes no access key for the account's root")
	}
	b := make([]byte, 40)
	if _, err := rand.Read(b); err != nil {
		return errorf(500, "ServiceFailure", "%v", err)
	}
	k := accessKey{ID: accessKeyPrefix + base32.StdEncoding.EncodeToString(b)[:10], Status: "Active", CreateDate: iamNow()}
	aerr := s.changeKeys(name, func(keys []accessKey) ([]accessKey, *apiError) {
		if len(keys) >= 2 {
			return nil, errorf(409, "LimitExceeded", "Cannot exceed quota for AccessKeysPerUser: 2")
		}
		return append(keys, k), nil
	})
	if aerr != nil {
		return aerr
	}
	writeMember(w, "CreateAccessKeyResponse", "CreateAccessKeyResult", "AccessKey", accessKeyListed{
		UserName: name, AccessKeyID: k.ID, Status: k.Status, CreateDate: k.CreateDate,
		SecretAccessKey: base64.StdEncoding.EncodeToString(b)[:40]})
	return nil
}

func (s *Server) listAccessKeys(w http.ResponseWriter, r *http.Request, p params) *apiError {
	name := s.userNamed(r, p)
	var user iamUser
	if name != "" {
		if aerr := s.loadIAM("user", name, &user); aerr != nil {
			return aerr
		}
	}
	out := []accessKeyListed{}
	for _, k := range user.AccessKeys {
		out = append(out, accessKeyListed{UserName: name, AccessKeyID: k.ID, Status: k.Status, CreateDate: k.CreateDate})
	}
	writeMembers(w, "ListAccessKeysResponse", "ListAccessKeysResult", "AccessKeyMetadata", out)
	return nil
}

func (s *Server) changeAccessKey(w http.ResponseWriter, r *http.Request, p params, remove bool) *apiError {
	name, id, status := s.userNamed(r, p), p.str("AccessKeyId"), p.str("Status")
	if !remove && status != "Active" && status != "Inactive" {
		return errorf(400, "ValidationError", "Status is Active or Inactive")
	}
	aerr := s.changeKeys(name, func(keys []accessKey) ([]accessKey, *apiError) {
		at := slices.IndexFunc(keys, func(k accessKey) bool { return k.ID == id })
		if at < 0 {
			return nil, errorf(404, "NoSuchEntity", "The Access Key with id %s cannot be found.", id)
		}
		if remove {
			return slices.Delete(keys, at, at+1), nil
		}
		keys[at].Status = status
		return keys, nil
	})
	if aerr != nil {
		return aerr
	}
	writeIAMEmpty(w, map[bool]string{true: "DeleteAccessKeyResponse", false: "UpdateAccessKeyResponse"}[remove])
	return nil
}

// checkAccessKey refuses a key of Nimbus's own that is switched off or gone. It
// is authentication, so --enforce-iam has no say.
func (s *Server) checkAccessKey(r *http.Request, service string) *apiError {
	id := accessKeyOf(r)
	if !strings.HasPrefix(id, accessKeyPrefix) {
		return nil
	}
	if _, active := s.userOfKey(id); active {
		return nil
	}
	if service == "s3" {
		return errorf(403, "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records.")
	}
	return errorf(403, "InvalidClientTokenId", "The security token included in the request is invalid.")
}

func (s *Server) userOfKey(id string) (*iamUser, bool) {
	for _, u := range list[iamUser](s, typeUser) {
		for _, k := range u.AccessKeys {
			if k.ID == id {
				return &u, k.Status == "Active"
			}
		}
	}
	return nil, false
}

// --- sessions with MFA -----------------------------------------------------

// sessionMFA reads SerialNumber and TokenCode from a request of STS and says
// when the caller proved itself, or zero when it sent neither. Two things ask:
// authorization, which looks, and the handler, which uses the code up.
func (s *Server) sessionMFA(c caller, p params, use bool) (int64, *apiError) {
	serial, code := p.str("SerialNumber"), p.str("TokenCode")
	if serial == "" && code == "" {
		return 0, nil
	}
	now := time.Now()
	if c.Principal.Kind != "user" || c.temporary || !s.takeCode(serial, c.Principal.Name, code, now, use) {
		return 0, errorf(403, "AccessDenied", "MultiFactorAuthentication failed with invalid MFA one time pass code.")
	}
	return now.Unix(), nil
}

type getSessionTokenResponse struct {
	Xmlns       string `xml:"xmlns,attr"`
	Credentials struct {
		AccessKeyID     string `xml:"AccessKeyId"`
		SecretAccessKey string
		SessionToken    string
		Expiration      string
	} `xml:"GetSessionTokenResult>Credentials"`
	Metadata responseMetadata `xml:"ResponseMetadata"`
}

// getSessionToken trades a user's own credentials, and a code if there is one,
// for temporary ones that may do what the user may.
func (s *Server) getSessionToken(w http.ResponseWriter, r *http.Request, p params) *apiError {
	c := s.resolveCaller(r, "sts")
	if c.temporary || c.Principal.Kind != "user" && c.Principal.Kind != "root" {
		return errorf(403, "AccessDenied", "Cannot call GetSessionToken with session credentials")
	}
	const day = 86400
	seconds, most := 43200, day*3/2
	if c.Principal.Kind == "root" {
		seconds = 3600
	}
	if text := p.str("DurationSeconds"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 900 || n > most {
			return errorf(400, "ValidationError", "DurationSeconds must be between 900 and %d", most)
		}
		seconds = n
		if c.Principal.Kind == "root" {
			seconds = min(n, 3600)
		}
	}
	at, aerr := s.sessionMFA(c, p, true)
	if aerr != nil {
		return aerr
	}
	facts := sessionFacts{User: c.Principal.ID, MFA: at}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second).Truncate(time.Second)
	doc := getSessionTokenResponse{Xmlns: namespaceFor("sts")}
	doc.Credentials.AccessKeyID = sessionKeyForFacts(facts)
	doc.Credentials.SecretAccessKey = stableID(facts.User+"/secret", 40)
	doc.Credentials.SessionToken = s.sessionTokenWith(facts, "session", deadline)
	doc.Credentials.Expiration = deadline.UTC().Format(time.RFC3339)
	doc.Metadata.RequestID = requestID()
	writeXML(w, 200, doc)
	return nil
}

// callerOfSession is the user, or the root, behind a GetSessionToken session.
func (s *Server) callerOfSession(f sessionFacts) (caller, bool) {
	if f.User == s.accountARN() {
		return s.rootCaller(), true
	}
	var user iamUser
	if s.loadIAM("user", roleNameFromARN(f.User), &user) != nil || user.Arn != f.User {
		return caller{}, false
	}
	return s.callerForUser(user), true
}

// sessionMay is what a GetSessionToken session may not do whatever its user
// may: anything of IAM's without MFA, and of STS's anything but two calls.
func sessionMay(c caller, service, action string) *apiError {
	if !c.userSession {
		return nil
	}
	switch {
	case service == "iam" && c.mfaAt == 0,
		service == "sts" && action != "AssumeRole" && action != "GetCallerIdentity" && action != "GetSessionToken":
		return errorf(403, "InvalidClientTokenId", "The security token included in the request is invalid")
	}
	return nil
}

// withMFA adds the two keys a session with MFA is asked about. A request signed
// with a long-term key has neither, which is AWS's rule and the trap in a Deny
// that asks for "false" and lets such a request through.
func withMFA(c caller, ctx map[string]string) {
	if c.mfaAt != 0 {
		ctx["aws:multifactorauthpresent"] = "true"
		ctx["aws:multifactorauthage"] = strconv.FormatInt(max(0, time.Now().Unix()-c.mfaAt), 10)
	} else if c.temporary {
		ctx["aws:multifactorauthpresent"] = "false"
	}
}
