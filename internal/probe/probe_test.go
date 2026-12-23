//go:build unix

package probe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

func TestReadTechnicalData(t *testing.T) {
	got, err := Read([]byte(`{"streams":[
		{"codec_name":"mjpeg","codec_type":"video","width":600,"height":900,"disposition":{"attached_pic":1}},
		{"codec_name":"hevc","profile":"Main 10","codec_type":"video","width":3840,"height":1600,"pix_fmt":"yuv420p10le","field_order":"progressive","avg_frame_rate":"24000/1001","color_transfer":"smpte2084","tags":{"BPS":"14000000"}},
		{"codec_name":"eac3","profile":"Dolby Digital Plus + Dolby Atmos","codec_type":"audio","channels":6,"channel_layout":"5.1(side)","bit_rate":"768000","tags":{"language":"ger"}},
		{"codec_name":"aac","codec_type":"audio","channels":2,"tags":{"language":"und"}},
		{"codec_name":"subrip","codec_type":"subtitle","disposition":{"forced":1},"tags":{"language":"eng"}}],
		"format":{"duration":"7265.4321","bit_rate":"16000000"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Codec != "hevc" || got.Width != 3840 || got.BitDepth != 10 || got.Range != domain.RangePQ || got.FPS != 23.976 || got.VideoBitrate != 14_000_000 || got.Bitrate != 16_000_000 || got.Duration != 7265.4 {
		t.Errorf("%+v", got)
	}
	if got.Lines() != 2160 {
		t.Errorf("a cropped picture counts as %d lines", got.Lines())
	}
	if len(got.Audio) != 2 || !got.Audio[0].Atmos || got.Audio[0].Language != "de" || got.Audio[1].Language != "" || len(got.Subtitles) != 1 || !got.Subtitles[0].Forced || got.Subtitles[0].Language != "en" {
		t.Errorf("%+v, %+v", got.Audio, got.Subtitles)
	}
	for name, answer := range map[string]string{"no video": `{"streams":[{"codec_type":"audio"}]}`, "only a cover": `{"streams":[{"codec_type":"video","disposition":{"attached_pic":1}}]}`} {
		if _, err := Read([]byte(answer)); !errors.Is(err, ErrNoVideo) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Read([]byte(`{"streams":`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("%v", err)
	}
}

func TestDynamicRange(t *testing.T) {
	for want, streams := range map[string][]string{
		domain.RangeSDR: {`"pix_fmt":"yuv420p"`, `"pix_fmt":"yuv420p","color_transfer":"bt709"`, `"pix_fmt":"yuv420p10le"`},
		domain.RangeHLG: {`"pix_fmt":"yuv420p10le","color_transfer":"arib-std-b67"`},
		domain.RangeDV:  {`"color_transfer":"smpte2084","side_data_list":[{"side_data_type":"DOVI configuration record"}]`},
		"":              {`"pix_fmt":"yuv420p10le","color_primaries":"bt2020"`, `"width":1`},
	} {
		for _, s := range streams {
			got, err := Read([]byte(`{"streams":[{"codec_type":"video",` + s + `}]}`))
			if err != nil || got.Range != want {
				t.Errorf("%s: %q, %v; want %q", s, got.Range, err, want)
			}
		}
	}
}

// tool replaces ffprobe with a script.
func tool(t *testing.T, script string) *Prober {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("ffprobe never runs as root")
	}
	path := filepath.Join(t.TempDir(), "ffprobe")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Prober{tool: path, limit: 10 * time.Second}
}

func video(t *testing.T) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "Secret title.mkv")
	if err := os.WriteFile(path, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestTheToolLearnsNeitherSecretsNorNames(t *testing.T) {
	t.Setenv("AZURE_CLIENT_SECRET", "secret-value")
	log := filepath.Join(t.TempDir(), "log")
	p := tool(t, `{ echo "$@"; /usr/bin/env; /bin/cat <&3; } > '`+log+`'
echo '{"streams":[{"codec_type":"video","width":1280,"height":720}]}'`)
	got, err := p.Probe(t.Context(), video(t))
	if err != nil || got.Height != 720 {
		t.Fatalf("%+v, %v", got, err)
	}
	seen, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"secret-value", "Secret title", "AZURE"} {
		if strings.Contains(string(seen), forbidden) {
			t.Errorf("%q reached the tool:\n%s", forbidden, seen)
		}
	}
	for _, wanted := range []string{"-protocol_whitelist file", "-format_whitelist matroska,", "content"} {
		if !strings.Contains(string(seen), wanted) {
			t.Errorf("%q is missing:\n%s", wanted, seen)
		}
	}
}

func TestTimeAndOutputAreLimited(t *testing.T) {
	slow := tool(t, "exec /bin/sleep 30")
	slow.limit = 300 * time.Millisecond
	started := time.Now()
	if _, err := slow.Probe(t.Context(), video(t)); !errors.Is(err, ErrTimeout) || time.Since(started) > 6*time.Second {
		t.Errorf("%v after %v", err, time.Since(started))
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	slow.limit = time.Minute
	if _, err := slow.Probe(ctx, video(t)); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if _, err := tool(t, "while :; do echo xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx; done").Probe(t.Context(), video(t)); !errors.Is(err, ErrInvalid) {
		t.Errorf("endless output: %v", err)
	}
	if _, err := tool(t, "exit 1").Probe(t.Context(), video(t)); !errors.Is(err, ErrInvalid) {
		t.Errorf("failure: %v", err)
	}
	if _, err := (&Prober{}).Probe(t.Context(), video(t)); !errors.Is(err, ErrTool) {
		t.Errorf("missing tool: %v", err)
	}
}
