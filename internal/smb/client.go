package smb

import (
	"crypto/rand"
	"crypto/rc4"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Client is as much of a client as the tests need, here and in the packages
// that serve shares. What a real one does is proven with Linux's own.
type Client struct {
	nc       net.Conn
	dialect  uint16
	hash     [64]byte
	message  uint64
	session  uint64
	tree     uint32
	sign     *cmac
	Unsigned bool   // send messages with no signature
	before   uint64 // the session that this one is to end
}

// Status is an answer that is no success.
type Status uint32

func (s Status) Error() string { return fmt.Sprintf("NTSTATUS 0x%08X", uint32(s)) }

// What a test compares with.
const (
	StatusSharingViolation = Status(statusSharingViolation)
	StatusAccessDenied     = Status(statusAccessDenied)
	StatusLogonFailure     = Status(statusLogonFailure)
	StatusNotFound         = Status(statusNameNotFound)
	StatusBadShare         = Status(statusBadNetworkName)
	StatusExists           = Status(statusNameCollision)
	StatusNotEmpty         = Status(statusDirectoryNotEmpty)
	StatusFull             = Status(statusDiskFull)
	StatusLocked           = Status(statusLockNotGranted)
	StatusConflict         = Status(statusLockConflict)
	StatusDeletePending    = Status(statusDeletePending)
	StatusBadName          = Status(statusNameInvalid)
	StatusClosed           = Status(statusFileClosed)
	StatusEnd              = Status(statusEndOfFile)
	StatusNoPath           = Status(statusPathNotFound)
	StatusInvalidSecurity  = Status(statusInvalidSecurity)
	StatusInvalidOwner     = Status(statusInvalidOwner)
	StatusGone             = Status(statusSessionDeleted)
)

// Dial connects, logs in and mounts a share.
func Dial(addr, user, password, share string, dialect uint16) (*Client, error) {
	return dial(addr, share, dialect, func(c *Client) error { return c.login(user, password) })
}

// DialTicket logs in with Kerberos: a token, and the key that comes of it.
func DialTicket(addr string, token, key []byte, share string, dialect uint16) (*Client, error) {
	return DialAgain(addr, token, key, 0, share, dialect)
}

// DialAgain is DialTicket for a client that had a session before, which is to end.
func DialAgain(addr string, token, key []byte, before uint64, share string, dialect uint16) (*Client, error) {
	return dial(addr, share, dialect, func(c *Client) error {
		c.before = before
		if err := c.negotiate(); err != nil {
			return err
		}
		return c.finish(token, key[:16])
	})
}

func dial(addr, share string, dialect uint16, login func(*Client) error) (*Client, error) {
	nc, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	c := &Client{nc: nc, dialect: dialect}
	_ = nc.SetDeadline(time.Now().Add(30 * time.Second))
	if err := login(c); err != nil {
		_ = nc.Close()
		return nil, err
	}
	if err := c.Mount(share); err != nil {
		_ = nc.Close()
		return nil, err
	}
	return c, nil
}

// Session is its number, which the client that comes after it names.
func (c *Client) Session() uint64 { return c.session }

func (c *Client) Close() { _ = c.nc.Close() }

// Send sends one command and answers what comes back for it, passing over the
// answer that says to wait.
func (c *Client) Send(command uint16, body []byte) ([]byte, error) {
	if err := c.Post(command, body); err != nil {
		return nil, err
	}
	for {
		h, msg, err := c.next()
		if err != nil {
			return nil, err
		}
		if st := status(le.Uint32(msg[8:])); st == statusPending {
			continue
		} else if st != statusOK && st != statusMoreProcessing && st != statusBufferOverflow {
			return nil, Status(st)
		}
		c.session, c.tree = h.session, h.tree
		return msg[headerLen:], nil
	}
}

// Post sends one and waits for nothing.
func (c *Client) Post(command uint16, body []byte) error {
	h := header{charge: 1, command: command, credits: 64, message: c.message, session: c.session, tree: c.tree}
	c.message++
	msg := h.answer(0, body)
	if c.sign != nil && !c.Unsigned {
		(&session{sign: c.sign}).seal(msg)
	}
	if c.sign == nil {
		(&conn{}).mix(&c.hash, msg)
	}
	return c.Raw(msg)
}

// Raw sends bytes as one message.
func (c *Client) Raw(msg []byte) error {
	_, err := c.nc.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(msg))), msg...))
	return err
}

func (c *Client) next() (header, []byte, error) {
	var n [4]byte
	if _, err := io.ReadFull(c.nc, n[:]); err != nil {
		return header{}, nil, err
	}
	msg := make([]byte, binary.BigEndian.Uint32(n[:]))
	if _, err := io.ReadFull(c.nc, msg); err != nil {
		return header{}, nil, err
	}
	h, ok := parseHeader(msg)
	if !ok {
		return h, nil, errors.New("no SMB message")
	}
	if c.sign != nil && !(&session{sign: c.sign}).signed(h, msg) {
		return h, nil, errors.New("the answer's signature is wrong")
	}
	return h, msg, nil
}

func (c *Client) negotiate() error {
	b := make([]byte, 36, 128)
	le.PutUint16(b, 36)
	le.PutUint16(b[2:], 1)
	b = le.AppendUint16(b, c.dialect)
	if c.dialect == dialect311 {
		b = pad8(b)
		le.PutUint32(b[28:], uint32(headerLen+len(b)))
		le.PutUint16(b[32:], 1)
		b = append(b, 1, 0, 6, 0, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0)
	}
	_, err := c.answered(cmdNegotiate, b)
	return err
}

func (c *Client) answered(command uint16, body []byte) ([]byte, error) {
	if err := c.Post(command, body); err != nil {
		return nil, err
	}
	h, msg, err := c.next()
	if err != nil {
		return nil, err
	}
	c.session = h.session
	st := status(le.Uint32(msg[8:]))
	if st != statusOK && st != statusMoreProcessing {
		return nil, Status(st)
	}
	if st == statusMoreProcessing || command == cmdNegotiate {
		(&conn{}).mix(&c.hash, msg)
	}
	return msg, nil
}

func setup(token []byte) []byte {
	b := make([]byte, 24, 24+len(token))
	le.PutUint16(b, 25)
	le.PutUint16(b[12:], headerLen+24)
	le.PutUint16(b[14:], uint16(len(token)))
	return append(b, token...)
}

func (c *Client) login(user, password string) error {
	if err := c.negotiate(); err != nil {
		return err
	}
	first := append([]byte(ntlmSignature), 1, 0, 0, 0)
	first = le.AppendUint32(first, ntlmUnicode|ntlmKeyExchange|ntlmExtended)
	msg, err := c.answered(cmdSessionSetup, setup(first))
	if err != nil {
		return err
	}
	challenge := msg[headerLen+8:]
	if ntlmType(challenge) != 2 {
		return errors.New("no challenge")
	}
	info := challenge[le.Uint32(challenge[44:]):][:le.Uint16(challenge[40:])]
	blob := append([]byte{1, 1, 0, 0, 0, 0, 0, 0}, le.AppendUint64(nil, fileTime(time.Now()))...)
	blob = append(append(blob, 1, 2, 3, 4, 5, 6, 7, 8, 0, 0, 0, 0), info...)
	nt := md4(toUTF16(password))
	v2 := hmacMD5(nt[:], toUTF16(upper(user)))
	proof := hmacMD5(v2, challenge[24:32], blob)
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	sealed := make([]byte, 16)
	r, _ := rc4.NewCipher(hmacMD5(v2, proof))
	r.XORKeyStream(sealed, key)

	last := make([]byte, 72)
	copy(last, ntlmSignature)
	le.PutUint32(last[8:], 3)
	for at, v := range map[int][]byte{20: append(proof, blob...), 36: toUTF16(user), 52: sealed} {
		le.PutUint16(last[at:], uint16(len(v)))
		le.PutUint32(last[at+4:], uint32(len(last)))
		last = append(last, v...)
	}
	le.PutUint32(last[60:], ntlmUnicode|ntlmKeyExchange|ntlmExtended)
	return c.finish(last, key)
}

// finish sends the last message of a login. The answer to it is signed with keys
// that come from it.
func (c *Client) finish(last, key []byte) error {
	b := setup(last)
	le.PutUint64(b[16:], c.before)
	if err := c.Post(cmdSessionSetup, b); err != nil {
		return err
	}
	if c.dialect == dialect311 {
		key = deriveKey(key, "SMBSigningKey\x00", string(c.hash[:]))
	} else {
		key = deriveKey(key, "SMB2AESCMAC\x00", "SmbSign\x00")
	}
	c.sign = newCMAC(key)
	h, msg, err := c.next()
	c.session = h.session
	if len(msg) == 0 && err != nil && h.command == cmdSessionSetup {
		return Status(statusLogonFailure) // which nobody can have signed
	}
	return err
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

// Mount connects to a share.
func (c *Client) Mount(share string) error {
	name := toUTF16(`\\nimbus\` + share)
	b := make([]byte, 8)
	le.PutUint16(b, 9)
	le.PutUint16(b[4:], headerLen+8)
	le.PutUint16(b[6:], uint16(len(name)))
	_, err := c.Send(cmdTreeConnect, append(b, name...))
	return err
}

// How a file is opened.
type How struct {
	Access, Share, Disposition, Options uint32
	// Security is the descriptor that a new file is to have.
	Security []byte
}

// The usual ways.
var (
	ReadIt   = How{0x00120089, 7, howOpen, 0, nil}
	WriteIt  = How{0x0013019f, 7, howOpenIf, optFile, nil}
	NewIt    = How{0x0013019f, 7, howCreate, optFile, nil}
	AloneIt  = How{0x0013019f, 0, howOpen, optFile, nil}
	DirIt    = How{0x0013019f, 7, howOpenIf, optDirectory, nil}
	RemoveIt = How{0x00010080, 7, howOpen, optDeleteOnClose, nil}
)

// Open opens a path and answers its handle.
func (c *Client) Open(path string, how How) (uint64, error) {
	name := toUTF16(path)
	b := make([]byte, 56)
	le.PutUint16(b, 57)
	le.PutUint32(b[24:], how.Access)
	le.PutUint32(b[32:], how.Share)
	le.PutUint32(b[36:], how.Disposition)
	le.PutUint32(b[40:], how.Options)
	le.PutUint16(b[44:], headerLen+56)
	le.PutUint16(b[46:], uint16(len(name)))
	b = append(b, name...)
	if how.Security == nil {
		b = append(b, 0)
	} else { // a context that has it
		b = append(b, make([]byte, -len(b)&7)...)
		le.PutUint32(b[48:], uint32(headerLen+len(b)))
		le.PutUint32(b[52:], uint32(24+len(how.Security)))
		in := make([]byte, 24)
		le.PutUint16(in[4:], 16)
		le.PutUint16(in[6:], 4)
		le.PutUint16(in[10:], 24)
		le.PutUint32(in[12:], uint32(len(how.Security)))
		copy(in[16:], "SecD")
		b = append(append(b, in...), how.Security...)
	}
	out, err := c.Send(cmdCreate, b)
	if err != nil {
		return 0, err
	}
	return le.Uint64(out[72:]), nil
}

func (c *Client) CloseFile(id uint64) error {
	b := make([]byte, 24)
	le.PutUint16(b, 24)
	le.PutUint64(b[8:], id)
	le.PutUint64(b[16:], id)
	_, err := c.Send(cmdClose, b)
	return err
}

func (c *Client) Read(id uint64, at int64, n int) ([]byte, error) {
	b := make([]byte, 49)
	le.PutUint16(b, 49)
	le.PutUint32(b[4:], uint32(n))
	le.PutUint64(b[8:], uint64(at))
	le.PutUint64(b[16:], id)
	le.PutUint64(b[24:], id)
	out, err := c.Send(cmdRead, b)
	if err != nil {
		return nil, err
	}
	return out[16:][:le.Uint32(out[4:])], nil
}

func (c *Client) Write(id uint64, at int64, data []byte) error {
	b := make([]byte, 48)
	le.PutUint16(b, 49)
	le.PutUint16(b[2:], headerLen+48)
	le.PutUint32(b[4:], uint32(len(data)))
	le.PutUint64(b[8:], uint64(at))
	le.PutUint64(b[16:], id)
	le.PutUint64(b[24:], id)
	_, err := c.Send(cmdWrite, append(b, data...))
	return err
}

// Set sets one information class of a file.
func (c *Client) Set(id uint64, class byte, data []byte) error {
	b := make([]byte, 32)
	le.PutUint16(b, 33)
	b[2], b[3] = infoFile, class
	le.PutUint32(b[4:], uint32(len(data)))
	le.PutUint16(b[8:], headerLen+32)
	le.PutUint64(b[16:], id)
	le.PutUint64(b[24:], id)
	_, err := c.Send(cmdSetInfo, append(b, data...))
	return err
}

// Security reads parts of a file's security descriptor, asking first how large
// they are, and SetSecurity writes them.
func (c *Client) Security(id uint64, parts, room uint32) ([]byte, error) {
	b := make([]byte, 40)
	le.PutUint16(b, 41)
	b[2] = infoSecurity
	le.PutUint32(b[4:], room)
	le.PutUint32(b[16:], parts)
	le.PutUint64(b[24:], id)
	le.PutUint64(b[32:], id)
	out, err := c.Send(cmdQueryInfo, append(b, 0))
	if err != nil {
		return nil, err
	}
	return out[8:][:le.Uint32(out[4:])], nil
}

func (c *Client) SetSecurity(id uint64, parts uint32, data []byte) error {
	b := make([]byte, 32)
	le.PutUint16(b, 33)
	b[2] = infoSecurity
	le.PutUint32(b[4:], uint32(len(data)))
	le.PutUint16(b[8:], headerLen+32)
	le.PutUint32(b[12:], parts)
	le.PutUint64(b[16:], id)
	le.PutUint64(b[24:], id)
	_, err := c.Send(cmdSetInfo, append(b, data...))
	return err
}

func (c *Client) Rename(id uint64, to string, replace bool) error {
	name := toUTF16(to)
	b := make([]byte, 20)
	if replace {
		b[0] = 1
	}
	le.PutUint32(b[16:], uint32(len(name)))
	return c.Set(id, 10, append(b, name...))
}

func (c *Client) Resize(id uint64, size int64) error {
	return c.Set(id, 20, le.AppendUint64(nil, uint64(size)))
}

// Lock locks a range, or with unlock lets it go. wait waits for whoever has it.
func (c *Client) Lock(id, from, n uint64, exclusive, unlock, wait bool) error {
	_, err := c.Send(cmdLock, lockBody(id, from, n, exclusive, unlock, wait))
	return err
}

func lockBody(id, from, n uint64, exclusive, unlock, wait bool) []byte {
	b := make([]byte, 48)
	le.PutUint16(b, 48)
	le.PutUint16(b[2:], 1)
	le.PutUint64(b[8:], id)
	le.PutUint64(b[16:], id)
	le.PutUint64(b[24:], from)
	le.PutUint64(b[32:], n)
	flags := uint32(lockShared)
	if exclusive {
		flags = lockExclusive
	}
	if !wait {
		flags |= lockNow
	}
	if unlock {
		flags = lockUnlock
	}
	le.PutUint32(b[40:], flags)
	return b
}

// List is the names in a directory, without the two that are in each.
func (c *Client) List(path string) ([]string, error) {
	id, err := c.Open(path, How{0x00120089, 7, howOpen, optDirectory, nil})
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.CloseFile(id) }()
	var out []string
	star := toUTF16("*")
	for {
		b := make([]byte, 32)
		le.PutUint16(b, 33)
		b[2] = 37
		le.PutUint64(b[8:], id)
		le.PutUint64(b[16:], id)
		le.PutUint16(b[24:], headerLen+32)
		le.PutUint16(b[26:], uint16(len(star)))
		le.PutUint32(b[28:], 4096)
		r, err := c.Send(cmdQueryDirectory, append(b, star...))
		if err == Status(statusNoMoreFiles) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for r = r[8:]; ; {
			name := fromUTF16(r[104:][:le.Uint32(r[60:])])
			if name != "." && name != ".." {
				out = append(out, name)
			}
			next := le.Uint32(r)
			if next == 0 {
				break
			}
			r = r[next:]
		}
	}
}
