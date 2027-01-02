package runtime

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/artifact"
	"github.com/ttak0422/mimori/v2/internal/turn"
)

const figureInstructions = `When an interactive comparison or diagram substantially helps, keep an independent text answer and optionally attach a figure. Call mimori_html_preview with a short title and self-contained inline HTML, inspect the image, then mimori_html_render with that exact id. No files, links, scripts or external assets. Use details, static SVG, CSS, or input type=range with id and output for=thatID (optional data-factor multiplier), data-bar=thatID for a live width. Supported clients show the preview inline after your answer. The interactive viewer opens only on a user's selection. If unavailable, use Markdown.`

var figureTools = []reviewTool{
	spec("mimori_html_preview", "Validate and preview a self-contained figure of at most 96 KiB. The image and temporary id are private to this run.", "title", "html"),
	spec("mimori_html_render", "Attach exactly the previewed figure by its unexpired id to this run.", "id"),
}

// Never write a figure, including its title or screenshot, to the history
// index. A closed viewer or a restarted daemon cannot invalidate the answer.
type Figure struct {
	ID, Run, Title string
	Height         int
	Expires        int64
	Attached       bool
	Line           int                `json:",omitempty"` // After this 1-based transcript line, or -1 if no longer visible.
	PNG            []byte             `json:",omitempty"`
	Document       *artifact.Document `json:",omitempty"`
}

func (r *run) htmlEnabled() bool {
	return r.mayReview() && artifact.Available()
}
func (s *session) removeFigure(id string) {
	delete(s.figures, id)
	delete(s.text.figureLines, id)
}
func (s *session) expireFigures(now int64) {
	for id, f := range s.figures {
		if f.Expires <= now {
			s.removeFigure(id)
		}
	}
}
func (s *session) figureList(run string) []Figure {
	now := time.Now().UnixMilli()
	var out []Figure
	for _, f := range s.figures {
		if !f.Attached || f.Expires <= now || (run != "" && run != f.Run) {
			continue
		}
		f.Document, f.PNG = nil, nil
		f.Line = s.text.figureLine(f.ID)
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b Figure) int {
		if a.Expires != b.Expires {
			return int(b.Expires - a.Expires)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (s *session) figure(q Request) Response {
	out := Response{ID: s.ID, Protocol: ProtocolVersion}
	if q.Action == "artifact" && q.Decision == "" {
		out.Figures = s.figureList(q.Run)
		return out
	}
	f, ok := s.figures[q.Decision]
	if !ok || f.Run != q.Run || !f.Attached || f.Expires <= time.Now().UnixMilli() || f.Document == nil {
		return Response{Error: "figure expired or belongs to another run"}
	}
	if q.Action == "discard-artifact" {
		s.removeFigure(f.ID)
		return out
	}
	if q.Field == "preview" {
		f.Document = nil
		f.PNG = slices.Clone(f.PNG)
	} else {
		v := *f.Document
		f.Document, f.PNG = &v, nil
	}
	out.Figures = []Figure{f}
	return out
}

func (r *run) figureTool(name string, args map[string]string) toolResponse {
	r.Lock()
	defer r.Unlock()
	check := func() error {
		if err := r.checkTool(); err != nil {
			return err
		}
		if !r.htmlEnabled() {
			return turn.ErrIdentity
		}
		return r.toolPermitted(name)
	}
	if err := check(); err != nil {
		return toolResult(nil, err)
	}
	s := r.s
	now := time.Now()
	s.expireFigures(now.UnixMilli())
	if name == "mimori_html_render" {
		f, ok := s.figures[args["id"]]
		if !ok || f.Run != r.key.Turn || len(args) != 1 || f.Document == nil {
			return toolResult(nil, errors.New("preview expired or belongs to another run"))
		}
		if !f.Attached {
			f.Attached = true
			f.Expires = now.Add(time.Hour).UnixMilli()
			s.figures[f.ID] = f
			s.text.followFigure(f.ID)
			r.signal()
		}
		return toolResult(fields{"id": f.ID, "attached": true, "expires": f.Expires}, nil)
	}
	if name != "mimori_html_preview" || len(args) != 2 || s.previewing || len(s.figures) >= 16 {
		return toolResult(nil, errors.New("figure unavailable or limit reached"))
	}
	s.previewing = true
	defer func() { s.previewing = false }()
	r.Unlock()
	doc, err := artifact.Prepare(args["title"], args["html"])
	var preview artifact.Preview
	if err == nil {
		preview, err = artifact.Snapshot(r.ctx, doc)
	}
	r.Lock()
	if err != nil {
		return toolResult(nil, err)
	}
	if err = check(); err != nil {
		return toolResult(nil, err)
	}
	if s.figures == nil {
		s.figures = map[string]Figure{}
	}
	id := "figure-" + digest([]any{r.key, doc})[:32]
	f, ok := s.figures[id]
	if !ok {
		f = Figure{ID: id, Run: r.key.Turn, Title: doc.Title, Document: &doc, PNG: preview.PNG, Height: preview.Height, Expires: time.Now().Add(10 * time.Minute).UnixMilli()}
		s.figures[id] = f
	}
	res := toolResult(fields{"id": id, "height": f.Height, "expires": f.Expires}, nil)
	res.Image = f.PNG
	return res
}
