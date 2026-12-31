package smb

import (
	"encoding/binary"
	"errors"
	"time"
)

var le = binary.LittleEndian

const headerLen = 64

// Commands.
const (
	cmdNegotiate = iota
	cmdSessionSetup
	cmdLogoff
	cmdTreeConnect
	cmdTreeDisconnect
	cmdCreate
	cmdClose
	cmdFlush
	cmdRead
	cmdWrite
	cmdLock
	cmdIoctl
	cmdCancel
	cmdEcho
	cmdQueryDirectory
	cmdChangeNotify
	cmdQueryInfo
	cmdSetInfo
	cmdOplockBreak
)

const (
	flagResponse = 1
	flagAsync    = 2
	flagRelated  = 4
	flagSigned   = 8
)

// status is an NTSTATUS.
type status uint32

const (
	statusOK                 status = 0
	statusPending            status = 0x00000103
	statusBufferOverflow     status = 0x80000005
	statusNoMoreFiles        status = 0x80000006
	statusInvalidInfoClass   status = 0xC0000003
	statusInfoLengthMismatch status = 0xC0000004
	statusInvalidParameter   status = 0xC000000D
	statusNoSuchFile         status = 0xC000000F
	statusInvalidDevice      status = 0xC0000010
	statusEndOfFile          status = 0xC0000011
	statusMoreProcessing     status = 0xC0000016
	statusAccessDenied       status = 0xC0000022
	statusBufferTooSmall     status = 0xC0000023
	statusInvalidSecurity    status = 0xC0000079
	statusInvalidOwner       status = 0xC000005A
	statusNameInvalid        status = 0xC0000033
	statusNameNotFound       status = 0xC0000034
	statusNameCollision      status = 0xC0000035
	statusPathNotFound       status = 0xC000003A
	statusSharingViolation   status = 0xC0000043
	statusEASNotSupported    status = 0xC000004F
	statusLockConflict       status = 0xC0000054
	statusLockNotGranted     status = 0xC0000055
	statusDeletePending      status = 0xC0000056
	statusLogonFailure       status = 0xC000006D
	statusRangeNotLocked     status = 0xC000007E
	statusDiskFull           status = 0xC000007F
	statusInsufficient       status = 0xC000009A
	statusWriteProtected     status = 0xC00000A2
	statusFileIsDirectory    status = 0xC00000BA
	statusNotSupported       status = 0xC00000BB
	statusNameDeleted        status = 0xC00000C9
	statusBadNetworkName     status = 0xC00000CC
	statusDirectoryNotEmpty  status = 0xC0000101
	statusNotADirectory      status = 0xC0000103
	statusCancelled          status = 0xC0000120
	statusCannotDelete       status = 0xC0000121
	statusFileClosed         status = 0xC0000128
	statusFSDriverRequired   status = 0xC000019C
	statusSessionDeleted     status = 0xC0000203
	statusNoEAs              status = 0xC0000052
)

// What a Share or a File refuses with.
var (
	ErrNotExist = errors.New("no such file or directory")
	ErrNoParent = errors.New("no such parent directory")
	ErrExist    = errors.New("it is there already")
	ErrIsDir    = errors.New("it is a directory")
	ErrNotDir   = errors.New("it is not a directory")
	ErrNotEmpty = errors.New("the directory is not empty")
	ErrName     = errors.New("the name is not allowed")
	ErrFull     = errors.New("the share is full")
	ErrInUse    = errors.New("it is in use")
	ErrReadOnly = errors.New("it is read-only")
	ErrDenied   = errors.New("access is denied")
	ErrGone     = errors.New("it was deleted")
)

func statusOf(err error) status {
	for _, e := range []struct {
		err error
		is  status
	}{
		{nil, statusOK}, {ErrNotExist, statusNameNotFound}, {ErrNoParent, statusPathNotFound}, {ErrExist, statusNameCollision},
		{ErrIsDir, statusFileIsDirectory}, {ErrNotDir, statusNotADirectory}, {ErrNotEmpty, statusDirectoryNotEmpty},
		{ErrName, statusNameInvalid}, {ErrFull, statusDiskFull}, {ErrInUse, statusSharingViolation},
		{ErrReadOnly, statusCannotDelete}, {ErrDenied, statusAccessDenied}, {ErrGone, statusFileClosed},
	} {
		if errors.Is(err, e.err) {
			return e.is
		}
	}
	return statusInvalidParameter
}

// header is the part of a request's header that something reads.
type header struct {
	charge, command, credits uint16
	flags, next              uint32
	message, async, session  uint64
	tree                     uint32
}

func parseHeader(b []byte) (h header, ok bool) {
	if len(b) < headerLen || string(b[:4]) != "\xfeSMB" || le.Uint16(b[4:]) != headerLen {
		return h, false
	}
	return header{
		charge: le.Uint16(b[6:]), command: le.Uint16(b[12:]), credits: le.Uint16(b[14:]),
		flags: le.Uint32(b[16:]), next: le.Uint32(b[20:]), message: le.Uint64(b[24:]),
		async: le.Uint64(b[32:]), tree: le.Uint32(b[36:]), session: le.Uint64(b[40:]),
	}, true
}

func (h header) answer(st status, body []byte) []byte {
	b := make([]byte, headerLen, headerLen+len(body)+8)
	copy(b, "\xfeSMB")
	le.PutUint16(b[4:], headerLen)
	le.PutUint16(b[6:], h.charge)
	le.PutUint32(b[8:], uint32(st))
	le.PutUint16(b[12:], h.command)
	le.PutUint16(b[14:], h.credits)
	le.PutUint32(b[16:], h.flags)
	le.PutUint64(b[24:], h.message)
	if h.flags&flagAsync != 0 {
		le.PutUint64(b[32:], h.async)
	} else {
		le.PutUint32(b[36:], h.tree)
	}
	le.PutUint64(b[40:], h.session)
	return append(b, body...)
}

// part is the bytes at an offset counted from the header, as SMB counts them,
// or ok false where they are not all there.
func part(msg []byte, off, n int) (b []byte, ok bool) {
	if n == 0 {
		return nil, true
	}
	if off < headerLen || off > len(msg) || n < 0 || n > len(msg)-off {
		return nil, false
	}
	return msg[off : off+n], true
}

// errorBody has a byte after its fields, though it says that it has none.
func errorBody() []byte { return []byte{9, 0, 0, 0, 0, 0, 0, 0, 0} }

const epoch = 116444736000000000 // 1970 in the 100 ns since 1601 that Windows counts

func fileTime(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	return uint64(t.Unix()*1e7 + int64(t.Nanosecond())/100 + epoch)
}

func fromFileTime(v uint64) time.Time {
	d := int64(v) - epoch
	return time.Unix(d/1e7, d%1e7*100).UTC()
}

func pad8(b []byte) []byte {
	for len(b)%8 != 0 {
		b = append(b, 0)
	}
	return b
}
