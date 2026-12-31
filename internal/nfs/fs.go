// Package nfs is an NFS 4.1 server, as much of one as it takes for a Linux
// machine to mount a file share with (RFC 8881 over TCP, RFC 5531 for the calls
// and RFC 4506 for how things are written). It knows nothing of Azure: what is
// exported it asks of its Exports.
//
// NFS has no login. A client says which user it is, and is believed: what
// protects a share is who can reach the server, which is Config.Admit.
//
// Left out: Kerberos, delegations and layouts (a client asks for them and is
// told there are none, so that it asks for each read and sends each write),
// devices, ACLs and extended attributes.
package nfs

import "time"

// Export is a share. Its nodes have one lock between them, which is its own
// business.
type Export interface {
	Root() (Node, error)
	// Find is the node with an id, which a client may still name after a
	// restart of the server: ErrStale when it is gone.
	Find(id uint64) (Node, error)
	// Instance differs between a share and another one made later by its name.
	Instance() uint64
	Space() (total, free int64)
	Squash() Squash
}

// Squash says which users a client may not be.
type Squash int

const (
	NoSquash   Squash = iota
	RootSquash        // root is nobody
	AllSquash         // everybody is
)

// Exports finds what is exported. A path has two parts, as Azure's have: the
// account and the share.
type Exports interface {
	Accounts() []string
	Shares(account string) []string
	Share(account, name string) Export // nil for none
}

type Kind uint32

// The kinds, with their numbers on the wire.
const (
	File    Kind = 1
	Dir     Kind = 2
	Symlink Kind = 5
	Socket  Kind = 6
	Pipe    Kind = 7
)

// Attr is what is known of a node.
type Attr struct {
	Kind                      Kind
	ID                        uint64
	Size                      int64
	Used                      int64
	Mode, UID, GID            uint32
	Access, Modified, Changed time.Time
	Change                    uint64 // another number after each change
	Links                     uint32
}

// Set is what a client changes. Nil stays.
type Set struct {
	Size             *int64
	Mode, UID, GID   *uint32
	Access, Modified *time.Time
}

type Entry struct {
	Name string
	Node Node
}

// Node is a file, a directory or a link, whatever it is called by now. Its
// methods answer an Errno.
type Node interface {
	Attr() (Attr, error)
	Set(Set) error
	Lookup(name string) (Node, error)
	Parent() (Node, error)
	List() ([]Entry, error) // in the order of their ids
	// Make makes one. target is what a symbolic link says.
	Make(name string, kind Kind, mode, uid, gid uint32, target string) (Node, error)
	// Link gives a file of the same export one more name, in this directory.
	Link(name string, file Node) error
	Remove(name string) error
	Rename(name string, to Node, as string) error
	Target() (string, error)
	ReadAt(p []byte, at int64) (int, error)
	WriteAt(p []byte, at int64) error
	Sync()
}

// Errno is an error as the wire has it.
type Errno uint32

func (e Errno) Error() string {
	if s := names[e]; s != "" {
		return s
	}
	return "NFS error"
}

const (
	ErrPerm            Errno = 1
	ErrNoEnt           Errno = 2
	ErrIO              Errno = 5
	ErrAccess          Errno = 13
	ErrExist           Errno = 17
	ErrXDev            Errno = 18
	ErrNotDir          Errno = 20
	ErrIsDir           Errno = 21
	ErrInval           Errno = 22
	ErrFBig            Errno = 27
	ErrNoSpace         Errno = 28
	ErrNameTooLong     Errno = 63
	ErrNotEmpty        Errno = 66
	ErrStale           Errno = 70
	errBadHandle       Errno = 10001
	errNotSupported    Errno = 10004
	errTooSmall        Errno = 10005
	errServerFault     Errno = 10006
	errDelay           Errno = 10008
	errBadOwner        Errno = 10039
	errOldState        Errno = 10024
	errDenied          Errno = 10010
	errResource        Errno = 10018
	errNoHandle        Errno = 10020
	errMinorVersion    Errno = 10021
	errStaleClient     Errno = 10022
	errBadState        Errno = 10025
	errNotSame         Errno = 10027
	errLockRange       Errno = 10028
	errSymlink         Errno = 10029
	errAttr            Errno = 10032
	errBadXDR          Errno = 10036
	errLocksHeld       Errno = 10037
	errOpenMode        Errno = 10038
	ErrBadChar         Errno = 10040
	ErrBadName         Errno = 10041
	errIllegal         Errno = 10044
	errBadSession      Errno = 10052
	errBadSlot         Errno = 10053
	errClientBusy      Errno = 10074
	errMisordered      Errno = 10063
	errSequencePos     Errno = 10064
	errTooManyOps      Errno = 10070
	errNotInSession    Errno = 10071
	errRetryUncached   Errno = 10068
	errCompleteAlready Errno = 10054
	errWrongType       Errno = 10083
	errEncrUnsupported Errno = 10079
)

var names = map[Errno]string{ErrNoEnt: "no such file", ErrExist: "it exists", ErrAccess: "not allowed", ErrPerm: "not permitted",
	ErrNotEmpty: "not empty", ErrNoSpace: "no space", ErrStale: "gone", ErrNotDir: "not a directory", ErrIsDir: "a directory"}
