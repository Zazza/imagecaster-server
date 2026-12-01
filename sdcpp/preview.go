package sdcpp

import (
	"context"
	"encoding/json"
	"imagecaster-server/imgb64"
	"net/http"
	"slices"
	"time"
)

const (
	previewInterval          = 1
	maxPreviewBase64         = 48 << 20
	maxPreviewSide           = 8192
	previewCapabilityTimeout = 5 * time.Second
)

func (f *Facade) fullVAEPreview(ctx context.Context) bool {
	code, body, err := f.do(ctx, http.MethodGet, "/sdcpp/v1/capabilities", nil, previewCapabilityTimeout)
	if err != nil || code != http.StatusOK {
		return false
	}
	var caps struct {
		Modes []string `json:"preview_modes"`
	}
	return json.Unmarshal(body, &caps) == nil && slices.Contains(caps.Modes, "vae")
}

func (s *jobStore) updatePreview(j *job, n nativeJob) {
	s.mu.Lock()
	enabled := j.st.PreviewAvailable && !terminal(j.st.Status)
	s.mu.Unlock()
	if !enabled {
		return
	}
	p := n.Preview
	if terminal(n.Status) || (n.Progress.Stage != "" && n.Progress.Stage != "sampling") || (p != nil && n.Progress.Pass > p.Pass) {
		s.mu.Lock()
		j.st.Preview = nil
		s.mu.Unlock()
		return
	}
	if p == nil || p.Pass <= 0 || p.Step <= 0 || p.TotalSteps <= 0 || p.Step > p.TotalSteps || len(p.B64) > maxPreviewBase64 {
		return
	}
	w, h, err := imgb64.Size(p.B64)
	if err != nil || w > maxPreviewSide || h > maxPreviewSide || !imageLimits.Allowed(w, h) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if terminal(j.st.Status) {
		return
	}
	old := j.st.Preview
	if old != nil {
		if p.Pass < old.Pass || (p.Pass == old.Pass && p.Step < old.Step) {
			return
		}
		if p.Pass == old.Pass && p.Step == old.Step && p.B64 == old.B64 {
			return
		}
	}
	j.previewFrame++
	cp := *p
	cp.FrameID = j.previewFrame
	j.st.Preview = &cp
}
