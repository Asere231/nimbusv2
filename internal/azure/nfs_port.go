package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/nfs"
)

// The port that NFS shares are mounted from, open only while there is one. NFS
// has no login: on Azure the share's network keeps strangers out. Here the
// server answers this machine and its containers, and nobody else.

const defaultNFSPort = 4710

func (s *Server) nfsPort() int {
	if s.cfg.NFSPort != 0 {
		return s.cfg.NFSPort
	}
	return defaultNFSPort
}

type exportPort struct {
	mu  sync.Mutex
	srv *nfs.Server
}

func (s *Server) openExports() *armError {
	if s.tlsCfg == nil { // a server in a test, which opens no ports
		return nil
	}
	p := &s.exports
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.srv != nil {
		return nil
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", s.nfsPort()))
	if err != nil {
		return &armError{http.StatusConflict, "PortUnavailable", fmt.Sprintf(
			"NFS shares are mounted from port %d, and Nimbus cannot listen there: %v. Stop what holds the port, or start Nimbus with --azure-nfs-port.",
			s.nfsPort(), err)}
	}
	p.srv = nfs.New(nfs.Config{Exports: s.storage.Exports(), Closed: s.connClosed, Admit: func(c net.Conn) bool { return cloudnet.FromHere(cloudnet.SocketOf(c)) }})
	ln = s.cfg.Doors.Behind(s.nfsPort(), ln)
	go func(srv *nfs.Server) { _ = srv.Serve(ln) }(p.srv)
	return nil
}

func (s *Server) closeExports(needed func() bool) {
	s.exports.mu.Lock()
	defer s.exports.mu.Unlock()
	if s.exports.srv != nil && !needed() {
		s.exports.srv.Close()
		s.exports.srv = nil
	}
}

func (s *Server) keepNFSPort() {
	needed := func() bool {
		return len(s.store.List(func(r *core.Resource) bool {
			var b struct {
				Properties struct{ EnabledProtocols string }
			}
			return eq(r.Type, typeStorageShare) && json.Unmarshal(r.Body, &b) == nil && eq(b.Properties.EnabledProtocols, "NFS")
		})) > 0
	}
	if !needed() {
		go s.closeExports(needed)
		return
	}
	if aerr := s.openExports(); aerr != nil {
		log.Printf("nimbus: %s", aerr.Message)
	}
}

// nfsOptions are the options of an NFS mount that are passed on.
var nfsOptions = []string{"actimeo", "acregmin", "acregmax", "acdirmin", "acdirmax", "noac", "hard", "soft", "nconnect",
	"noresvport", "resvport", "retrans", "rsize", "wsize", "timeo", "ro", "rw", "vers", "nfsvers", "minorversion", "sec"}

// nfsMountOptions are the options that the kernel mounts an NFS share with, but
// for where this machine is. The version and the port are not to be changed.
//
// A client waits for ever for a server that is gone, and so would whatever ends
// its container. So it gives up here after some minutes, unless told otherwise.
func (s *Server) nfsMountOptions(account, share, options string) (string, error) {
	a := s.storage.Store().Account(account)
	switch {
	case a == nil:
		return "", fmt.Errorf("there is no storage account '%s' here", account)
	case a.Share(share) == nil:
		return "", fmt.Errorf("the storage account '%s' has no file share '%s'", account, share)
	case !a.Share(share).NFS:
		return "", fmt.Errorf("the share '%s' has SMB and not NFS: enabledProtocols decides that when it is made", share)
	case s.storageAccountSettings(account).HTTPSOnly:
		return "", fmt.Errorf("the storage account '%s' takes secure transfer only (supportsHttpsTrafficOnly), which NFS is not", account)
	}
	if aerr := s.openExports(); aerr != nil {
		return "", errors.New(aerr.Message)
	}
	o := "soft,timeo=300,retrans=3,noresvport"
	for _, opt := range strings.Split(options, ",") {
		opt = strings.TrimSpace(opt)
		switch key, _, _ := strings.Cut(opt, "="); key {
		case "", "vers", "nfsvers", "minorversion", "sec":
		default:
			o += "," + opt
		}
	}
	return o + fmt.Sprintf(",vers=4.1,sec=sys,proto=tcp,port=%d,clientaddr=0.0.0.0", s.nfsPort()), nil
}

// mountExport is an NFS share as Docker mounts it, at no path yet. export is
// /account/share, as Azure has it.
func (s *Server) mountExport(ctx context.Context, export, sub, options string) (docker.Mount, error) {
	account, share, _ := strings.Cut(strings.Trim(export, "/"), "/")
	o, err := s.nfsMountOptions(account, share, options)
	if err != nil {
		return docker.Mount{}, err
	}
	device := ":/" + account + "/" + share
	if sub != "" {
		device += path.Clean("/" + sub)
	}
	return docker.Mount{Options: map[string]string{"type": "nfs", "device": device, "o": "addr=" + s.daemonHost(ctx) + "," + o}}, nil
}
