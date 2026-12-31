package storage

import (
	"strconv"
	"strings"
	"time"
)

// SAS tokens of older service versions.
//
// A token is signed over a list of fields, and each service version that added
// a field added it to that list, so an old token needs its own list. The lists
// are Microsoft's (create-service-sas and create-user-delegation-sas, read
// 2026-12-27) and each was checked against tokens that a client of its time
// signed: testdata/sas_old_clients.txt.
//
// The danger in an old list is what is NOT on it. Anybody who holds a token can
// add a field its signature does not cover, so a token that carries one is
// refused by the field's name (laterFields).

const (
	sasVerResponseHeaders = "2013-08-15" // adds rscc, rscd, rsce, rscl, rsct
	sasVerVersion         = "2012-02-12" // adds sv itself
	sasVerServiceInPath   = "2015-02-21" // "/blob/account/..." and not "/account/..."
	sasVerDelegatedUser   = "2025-07-05" // user delegation: adds skdutid, sduoid
	sasVerSignedExtras    = "2026-04-06" // user delegation: adds srh, srq
)

// checkAge refuses a token of a version that has no such kind of SAS, and one
// with a field its version does not sign.
//
// The version is a date and is compared as text, so it must be one, and no field
// may hold a line break: the string to sign is lines, and a break inside a field
// would make two of one. Before the service's name was signed, that turned a
// container's token into one for a queue with the same name.
func (t *sasToken) checkAge(svc Service) *accessRefusal {
	if _, err := time.Parse(time.DateOnly, t.version); t.version != "" && err != nil {
		return authFailed("The SAS service version sv=" + strconv.Quote(t.version) + " is not a date, as 2026-04-06 is.")
	}
	for _, v := range []string{t.perms, t.start, t.expiry, t.identifier, t.ip, t.protocol, t.resource, t.snapshot, t.encScope,
		t.tableName, t.startPK, t.startRK, t.endPK, t.endRK, t.services, t.resTypes, t.rscc, t.rscd, t.rsce, t.rscl, t.rsct,
		t.keyObjectID, t.keyTenantID, t.keyStart, t.keyExpiry, t.keyService, t.keyVersion, t.authorizedOID, t.unauthorizedOID,
		t.correlationID, t.delegatedTenant, t.delegatedOID, t.requestHeaders, t.requestQuery} {
		if strings.ContainsAny(v, "\r\n") {
			return authFailed("A field of this SAS holds a line break: " + strconv.Quote(v) + ".")
		}
	}
	oldest, kind := "", ""
	switch {
	case t.services != "" || t.resTypes != "":
		oldest, kind = sasVerOldest, "an account SAS"
	case svc == ServiceFile:
		oldest, kind = sasVerServiceInPath, "a SAS for Azure Files"
	case svc == ServiceQueue || svc == ServiceTable:
		oldest, kind = sasVerResponseHeaders, "a SAS for a queue or a table"
	}
	if t.version < oldest {
		sv := "This one has no version (sv)."
		if t.version != "" {
			sv = "This one has sv=" + t.version + "."
		}
		return authFailed("Microsoft documents " + kind + " from service version " + oldest + " on. " + sv)
	}
	if t.version != "" && t.version < sasVerVersion {
		return authFailed("The service version (sv) of a SAS begins with " + sasVerVersion + "; an older token has none, " +
			"and this one has sv=" + t.version + ".")
	}
	for _, f := range t.laterFields() {
		if f.value != "" && t.version < f.since {
			sv := "of version " + t.version
			if t.version == "" {
				sv = "with no version (sv)"
			}
			return authFailed("This SAS carries " + f.name + "=" + strconv.Quote(f.value) + ", which is signed from service version " +
				f.since + " on. In a token " + sv + " nothing vouches for it, so anybody could have added it.")
		}
	}
	return nil
}

type sasField struct{ name, value, since string }

func (t *sasToken) laterFields() []sasField {
	version := ""
	if t.resource == "bv" {
		version = "bv"
	}
	return []sasField{
		{"rscc", t.rscc, sasVerResponseHeaders}, {"rscd", t.rscd, sasVerResponseHeaders},
		{"rsce", t.rsce, sasVerResponseHeaders}, {"rscl", t.rscl, sasVerResponseHeaders},
		{"rsct", t.rsct, sasVerResponseHeaders},
		{"sip", t.ip, sasVerOldest}, {"spr", t.protocol, sasVerOldest},
		{"sr", version, sasVerSignedResource}, {"sst", t.snapshot, sasVerSignedResource},
		{"saoid", t.authorizedOID, sasVerDirectory}, {"suoid", t.unauthorizedOID, sasVerDirectory},
		{"scid", t.correlationID, sasVerDirectory},
		{"ses", t.encScope, sasVerEncryptionScope},
		{"skdutid", t.delegatedTenant, sasVerDelegatedUser}, {"sduoid", t.delegatedOID, sasVerDelegatedUser},
		{"srh", t.requestHeaders, sasVerSignedExtras}, {"srq", t.requestQuery, sasVerSignedExtras},
	}
}

// olderStringToSign is the rest of a service SAS's string before 2015-04-05,
// after the five fields that every version has.
func (t *sasToken) olderStringToSign(svc Service, fields []string) (sts, layout string) {
	switch {
	case t.version < sasVerVersion:
		layout = "service/before " + sasVerVersion + " (the token has no sv)"
	case t.version < sasVerResponseHeaders:
		fields, layout = append(fields, t.version), "service/"+sasVerVersion
	case svc == ServiceQueue:
		fields, layout = append(fields, t.version), "queue/"+sasVerResponseHeaders
	case svc == ServiceTable:
		fields = append(fields, t.version, t.startPK, t.startRK, t.endPK, t.endRK)
		layout = "table/" + sasVerResponseHeaders
	default:
		fields = append(fields, t.version, t.rscc, t.rscd, t.rsce, t.rscl, t.rsct)
		layout = "service/" + sasVerResponseHeaders
	}
	return strings.Join(fields, "\n"), layout
}

// checkHour is the rule of tokens older than sv itself. Microsoft: "Prior to
// version 2012-02-12, a shared access signature not associated with a stored
// access policy could not have an active period that exceeded one hour." With no
// start the period begins when the token is used, which is Nimbus's reading.
func (t *sasToken) checkHour(now time.Time) *accessRefusal {
	if t.version >= sasVerVersion || t.identifier != "" {
		return nil
	}
	start := now
	if s, err := parseSASTime(t.start); err == nil {
		start = s
	}
	if end, err := parseSASTime(t.expiry); err == nil && end.Sub(start) > time.Hour {
		return authFailed("This SAS has no service version (sv), so it follows the rules from before " + sasVerVersion +
			": without a stored access policy it may last one hour, and it runs until " + t.expiry + ".")
	}
	return nil
}
