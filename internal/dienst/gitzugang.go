package dienst

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/melden"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/serverebene"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
)

// Git-Zugang für Nebenserver: Der Hauptserver gibt einem Nebenserver die
// SSH-Schlüssel von root mit config und known_hosts sowie ~/.gitconfig,
// damit git dort wie hier Code holt (etwa git pull von GitHub). Das geht
// beim Koppeln (Haken) oder später auf der Seite des Servers. Vorhandene
// Dateien bleiben, known_hosts bekommt nur fehlende Zeilen (wie die
// Server-Ebene beim Umzug). Jede Übergabe steht auf beiden Servern im
// Protokoll und geht als Mitteilung hinaus.

// gitAccessPath nimmt auf dem Nebenserver den Git-Zugang an.
const gitAccessPath = verbund.InternalPrefix + "git-zugang"

// gitAccessWhen steht in der Vorschau des Nebenservers.
const gitAccessWhen = "beim Übernehmen"

// GitAccessInfo nennt auf der Seite Server, was dieser Server als
// Git-Zugang weitergeben würde: nur Namen, keine Inhalte. Login sind
// Schlüssel, die sich auch an diesem Server als root anmelden; Notes
// nennt, was ~/.ssh/config braucht, aber nicht mitgeht.
type GitAccessInfo struct {
	Title string   `json:"titel"`
	Files []string `json:"dateien"`
	Login []string `json:"meldet_an,omitempty"`
	Notes []string `json:"hinweise,omitempty"`
}

// GitAccessReply ist die Antwort des Nebenservers: Zeilen wie beim Umzug
// („✓“ da oder übernommen, „·“ käme dazu, „!“ bleibt anders), Warn zählt
// die mit „!“ oder „✗“.
type GitAccessReply struct {
	Lines   []string `json:"zeilen"`
	Warn    int      `json:"warnungen"`
	Applied bool     `json:"uebernommen"`
}

// gitAccessInfo liest keine Inhalte (die Seite Server fragt sie laufend
// ab), siehe serverebene.GitPlan.
func (d *Dienst) gitAccessInfo() *GitAccessInfo {
	p := d.GitSource.GitPlan()
	if len(p.Paths) == 0 {
		return nil
	}
	return &GitAccessInfo{Title: serverebene.GitAccessTitle(p.Shown), Files: p.Paths, Login: p.Login, Notes: p.Notes}
}

// gitAccessWarnings sind die Hinweise zum Git-Zugang als „!“-Zeilen, wie
// sie auch der Nebenserver schreibt.
func gitAccessWarnings(info *GitAccessInfo, name string) []string {
	var out []string
	for _, k := range info.Login {
		out = append(out, "! "+k+" meldet sich auch an diesem Server als root an: Wer auf "+name+" root ist oder dort als Benutzer mit sudo arbeitet, etwa debian, kommt damit auch hierher.")
	}
	for _, n := range info.Notes {
		out = append(out, "! "+n)
	}
	return out
}

// gitAccessTo schickt den Git-Zugang an einen Nebenserver; ohne apply nur
// zur Vorschau, ohne Inhalte. Direkt nach dem Koppeln steht die Verbindung
// noch nicht: wait wartet bis zu einer halben Minute auf sie.
func (d *Dienst) gitAccessTo(ctx context.Context, name string, apply, wait bool) (GitAccessReply, error) {
	var rep GitAccessReply
	it, ok := d.GitSource.GitAccess()
	if !ok {
		return rep, errors.New("Auf diesem Server hat root weder SSH-Schlüssel noch known_hosts oder ~/.gitconfig; es gibt nichts weiterzugeben.")
	}
	lv := serverebene.Level{Apply: apply, Items: []serverebene.Item{it}}
	if !apply {
		lv.Items = serverebene.Strip(lv.Items)
	}
	body, _ := json.Marshal(lv)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var resp *http.Response
	var err error
	for try := 0; ; try++ {
		resp, err = d.Verbund.Open(ctx, name, http.MethodPost, gitAccessPath, http.Header{"Content-Type": {"application/json"}}, bytes.NewReader(body))
		var ce *verbund.CallError
		if err == nil || !wait || try >= 30 || !errors.As(err, &ce) || ce.Code != http.StatusServiceUnavailable {
			break
		}
		select {
		case <-ctx.Done():
			return rep, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		var ce *verbund.CallError
		if errors.As(err, &ce) && ce.Code == http.StatusNotFound && d.Verbund.Has(name) {
			return rep, fmt.Errorf("%s kennt den Git-Zugang noch nicht; bring ihn zuerst auf die Version dieses Servers (Seite Server).", name)
		}
		return rep, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rep); err != nil {
		return rep, fmt.Errorf("Antwort von %s nicht lesbar: %v", name, err)
	}
	if info := d.gitAccessInfo(); info != nil {
		w := gitAccessWarnings(info, name)
		rep.Lines = append(w, rep.Lines...)
		rep.Warn += len(w)
	}
	return rep, nil
}

// handleGitAccessPreview: POST /api/server/git-zugang/vorschau {name}
func (d *Dienst) handleGitAccessPreview(w http.ResponseWriter, r *http.Request) {
	var req serverNameRequest
	if !decode(w, r, &req) {
		return
	}
	if !d.Verbund.Has(req.Name) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Einen Server „" + clip(req.Name) + "“ gibt es hier nicht."})
		return
	}
	rep, err := d.gitAccessTo(r.Context(), req.Name, false, false)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// handleGitAccess: POST /api/server/git-zugang {name}
func (d *Dienst) handleGitAccess(w http.ResponseWriter, r *http.Request) {
	var req serverNameRequest
	if !decode(w, r, &req) {
		return
	}
	if !d.Verbund.Has(req.Name) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Einen Server „" + clip(req.Name) + "“ gibt es hier nicht."})
		return
	}
	gate, addr := visitor(r)
	// Die Übergabe läuft zu Ende, auch wenn der Browser vorher geht.
	rep, err := d.giveGitAccess(context.WithoutCancel(r.Context()), req.Name, false, gate, addr)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// giveGitAccess übergibt den Git-Zugang und hält es fest: Protokoll hier
// (drüben schreibt der Nebenserver selbst) und Mitteilung.
func (d *Dienst) giveGitAccess(ctx context.Context, name string, wait bool, gate, addr string) (GitAccessReply, error) {
	rep, err := d.gitAccessTo(ctx, name, true, wait)
	if err != nil {
		d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: clip("Git-Zugang an " + name + " ging nicht: " + err.Error()), Addr: addr, Gate: gate})
		return rep, err
	}
	title := "Git-Zugang von root"
	if info := d.gitAccessInfo(); info != nil {
		title = info.Title
	}
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Git-Zugang von root an " + name + " gegeben", Addr: addr, Gate: gate, Details: rep.Lines})
	who := ""
	if addr != "" {
		who = " Ausgelöst im Leitstand von " + addr + "."
	}
	d.sendNotice(melden.Message{Title: name + ": Git-Zugang von root übernommen", Priority: 3, Tags: []string{"key"},
		Text: clipLong(title+" ist jetzt auch auf "+name+"."+who) + "\n" + strings.Join(rep.Lines, "\n")})
	return rep, nil
}

// pairGitAccess gibt nach dem Koppeln den Git-Zugang mit, wenn der Haken
// gesetzt war. Ein Fehler hier lässt die Kopplung stehen.
func (d *Dienst) pairGitAccess(ctx context.Context, name string, out io.Writer, gate, addr string) {
	fmt.Fprintf(out, "\nGit-Zugang von root an %s …\n", name)
	rep, err := d.giveGitAccess(ctx, name, true, gate, addr)
	if err != nil {
		fmt.Fprintf(out, "  ! %v Nachholen geht auf der Seite von %s unter Git-Zugang.\n", err, name)
		return
	}
	for _, l := range rep.Lines {
		fmt.Fprintln(out, "  "+l)
	}
}

// handleGitAccessIn nimmt auf dem Nebenserver den Git-Zugang des
// Hauptservers an (oder zeigt ohne „uebernehmen“, was dazukäme).
func (d *Dienst) handleGitAccessIn(w http.ResponseWriter, r *http.Request) {
	var lv serverebene.Level
	dec := json.NewDecoder(io.LimitReader(r.Body, 8<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&lv); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Anfrage nicht lesbar."})
		return
	}
	if err := serverebene.CheckGitAccess(&lv); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	lv.Items = append(lv.Items, serverebene.GitAccessForAdmins(d.GitRoot, lv.Items[0])...)
	t := &serverebene.Target{Root: d.GitRoot, When: gitAccessWhen, Run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("beim Git-Zugang startet HostDeck nichts")
	}}
	var buf bytes.Buffer
	res := t.Do(r.Context(), lv, &buf)
	rep := GitAccessReply{Lines: []string{}, Warn: res.Warn, Applied: lv.Apply}
	for _, l := range strings.Split(buf.String(), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			rep.Lines = append(rep.Lines, l)
		}
	}
	if lv.Apply {
		gate, addr := visitor(r)
		d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Git-Zugang von root vom Hauptserver übernommen", Addr: addr, Gate: gate, Details: rep.Lines})
		d.logf("Git-Zugang vom Hauptserver übernommen (%d Hinweise)", res.Warn)
	}
	writeJSON(w, http.StatusOK, rep)
}
