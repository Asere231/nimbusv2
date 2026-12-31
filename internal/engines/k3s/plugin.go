package k3s

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
)

// A kubelet finds a volume driver by its socket in a directory of the node, and
// calls it there. Real clouds run the driver in a pod; here Nimbus is the
// driver, so there is no image to download. What is between the two is what the
// node's own busybox can do: inetd listens on the sockets, and starts a script
// for each connection (by name of its shell, as /run is mounted noexec), which
// gives it two pipes and says so. Nimbus reads that
// from one `docker exec`, and takes up each connection with another.

const (
	pluginDir  = "/run/nimbus-plugin"
	kubeletDir = "/var/lib/kubelet"
)

// PluginEndpoint is the socket where a driver takes work.
func PluginEndpoint(driver string) string { return kubeletDir + "/plugins/" + driver + "/csi.sock" }

// pluginScript begins with what an earlier Nimbus left: its processes outlive
// it, and a socket that nobody reads would hold up the kubelet. The registration
// socket is the last thing made, as the kubelet calls when it sees it, and has a
// new name each time: after a failure the kubelet leaves a name alone for up to
// two minutes. A number
// is a process of ours only if its command says so: the directory may be from
// before the node was started again.
const pluginScript = `D=` + pluginDir + `; N=$1; S=` + kubeletDir + `/plugins/$N; R=` + kubeletDir + `/plugins_registry
for p in $(cat $D/pid $D/c.*/pid 2>/dev/null); do grep -qs ${D#/run/} /proc/$p/cmdline && kill -9 $p; done
rm -rf $D $S/csi.sock $R/$N-*reg.sock
[ "$2" = stop ] && exit 0
mkdir -p $D $S $R && mkfifo $D/new || exit 1
cat > $D/one <<'END'
D=` + pluginDir + `
c=$(mktemp -d $D/c.XXXXXX) && mkfifo $c/in $c/out || exit 1
echo $$ > $c/pid
echo $c 1<>$D/new
cat $c/in & echo $! >> $c/pid
cat > $c/out
kill $! 2>/dev/null; rm -rf $c
END
chmod 700 $D
printf '%s stream unix nowait root /bin/sh sh %s\n' $S/csi.sock $D/one $R/$N-$(date +%s)-reg.sock $D/one > $D/conf
busybox inetd -f $D/conf & echo $! $$ > $D/pid
exec 3<>$D/new; exec cat $D/new`

// pluginConn ends when the kubelet's side does, which is when out has no writer
// any more. A background process has no standard input of its own, hence 3.
const pluginConn = `exec 3<&0; cat <&3 > $1/in & cat $1/out; kill $! 2>/dev/null; exit 0`

var pluginPipe = regexp.MustCompile(`^` + pluginDir + `/c\.[A-Za-z0-9]+$`)

// ServePlugin is a driver on one node, until ctx ends or the node does. serve
// has each connection.
func (e *Engine) ServePlugin(ctx context.Context, container, driver string, serve func(ctx context.Context, conn net.Conn)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines, w := io.Pipe()
	go func() {
		defer cancel()
		in := bufio.NewScanner(lines)
		for in.Scan() {
			if pipe := strings.TrimSpace(in.Text()); pluginPipe.MatchString(pipe) {
				go e.pluginConnection(ctx, container, pipe, serve)
			}
		}
	}()
	stdin, hold := io.Pipe()
	defer hold.Close()
	var errs strings.Builder
	code, err := e.docker.ExecStream(ctx, container, stdin, w, &errs, "sh", "-c", pluginScript, "sh", driver)
	w.Close()
	if err == nil && code != 0 && ctx.Err() == nil {
		err = fmt.Errorf("the volume driver %s could not listen: %s", driver, strings.TrimSpace(errs.String()))
	}
	return err
}

// StopPlugin takes a driver off a node.
func (e *Engine) StopPlugin(ctx context.Context, container, driver string) error {
	_, err := e.docker.Exec(ctx, container, "sh", "-c", pluginScript, "sh", driver, "stop")
	return err
}

func (e *Engine) pluginConnection(ctx context.Context, container, pipe string, serve func(context.Context, net.Conn)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	mine, theirs := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(ctx, mine)
	}()
	_, _ = e.docker.ExecStream(ctx, container, theirs, theirs, io.Discard, "sh", "-c", pluginConn, "sh", pipe)
	theirs.Close()
	<-done
}
