package telegram

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"time"
)

// Each desk has a persistent profile per member and a separate process per grant.
// Its SSH stdin is a lifetime signal, independent of individual browser sockets.
type deskServer struct {
	name string
	life io.WriteCloser
}

func (g *desktopGrant) close() {
	if g.cancel != nil {
		g.cancel()
	}
	if g.expiry != nil {
		g.expiry.Stop()
	}
	if g.desk != nil {
		g.desk.life.Close()
		g.desk = nil
	}
}

func isDesk(s string) bool { return s == "desk" || s == "desk1" || s == "desk2" }

// Caller holds d.mu. Expired passes do not occupy seats.
func (d *desktopAccess) freeSeat(id int64, mode string) int {
	used := [3]bool{}
	for other, g := range d.grants {
		if other != id && g.seat != 0 && time.Now().Before(g.until) {
			used[g.seat] = true
		}
	}
	for i := 1; i < len(used); i++ {
		if !used[i] && (mode == "desk" || mode == fmt.Sprintf("desk%d", i)) {
			return i
		}
	}
	return 0
}

func (d *desktopAccess) expireDesk(id int64, g *desktopGrant) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grants[id] != g {
		return
	}
	if left := time.Until(g.until); left > 0 {
		g.expiry.Reset(left)
		return
	}
	g.close()
	delete(d.grants, id)
}

const deskProgram = "python3 -I /workspace/.karita-rdp/desk.py "

func (d *desktopAccess) deskConnection(id int64, ctx context.Context, executable string) (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.grants[id]
	if id <= 0 || g == nil || g.ctx != ctx || ctx.Err() != nil || g.seat == 0 || !time.Now().Before(g.until) {
		return "", ""
	}
	if g.desk == nil {
		name := newSecret()
		if name == "" {
			return "", ""
		}
		cmd := exec.Command(executable, fmt.Sprintf("timeout 86420 "+deskProgram+"serve %s %d %d", name, id, g.seat))
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return "", ""
		}
		if cmd.Start() != nil {
			pipe.Close()
			return "", ""
		}
		server := &deskServer{name, pipe}
		g.desk = server
		go func() {
			cmd.Wait()
			d.mu.Lock()
			defer d.mu.Unlock()
			if g.desk == server {
				g.desk = nil
			}
		}()
	}
	return deskProgram + "join " + g.desk.name, fmt.Sprintf("desk%d", g.seat)
}
