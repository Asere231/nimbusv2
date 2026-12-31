package azure

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/smb"
)

// The port that file shares are mounted from. Azure's is 445, which on Windows
// the computer's own file sharing holds, so Nimbus has another, and whatever
// mounts a share has to be told it. It is open only while there is a share.

const defaultFilesPort = 4706

func (s *Server) filesPort() int {
	if s.cfg.FilesPort != 0 {
		return s.cfg.FilesPort
	}
	return defaultFilesPort
}

type sharePort struct {
	mu  sync.Mutex
	srv *smb.Server
}

// openFiles opens the port, or says why a share cannot be mounted.
func (s *Server) openFiles() *armError {
	if s.tlsCfg == nil { // a server in a test, which opens no ports
		return nil
	}
	p := &s.files
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.srv != nil {
		return nil
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", s.filesPort()))
	if err != nil {
		return &armError{http.StatusConflict, "PortUnavailable", fmt.Sprintf(
			"File shares are mounted from port %d, and Nimbus cannot listen there: %v. Stop what holds the port, or start Nimbus with --azure-files-port.",
			s.filesPort(), err)}
	}
	cfg := s.storage.SMB()
	cfg.Closed = s.connClosed
	p.srv = smb.New(cfg)
	ln = s.cfg.Doors.Behind(s.filesPort(), ln)
	go func(srv *smb.Server) { _ = srv.Serve(ln) }(p.srv)
	return nil
}

func (s *Server) closeFiles() { s.closeFilesUnless(func() bool { return false }) }

func (s *Server) closeFilesUnless(needed func() bool) {
	s.files.mu.Lock()
	defer s.files.mu.Unlock()
	if s.files.srv != nil && !needed() {
		s.files.srv.Close()
		s.files.srv = nil
	}
}

// keepFilesPort is keepAMQPPort for the shares. REST works without the port, so
// one that is taken stops nobody but whoever mounts.
func (s *Server) keepFilesPort() {
	s.keepNFSPort()
	needed := func() bool {
		return len(s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeStorageShare) })) > 0
	}
	if !needed() {
		go s.closeFilesUnless(needed)
		return
	}
	if aerr := s.openFiles(); aerr != nil {
		log.Printf("nimbus: %s", aerr.Message)
	}
}
