// Package probe reads the technical data of a video with ffprobe.
//
// Files come from anywhere, so ffprobe runs without privileges, without the
// environment of the application, with a time limit and with a limit for its
// output. It gets an open file instead of a name and may use no other protocol
// than "file".
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// Version changes whenever files have to be examined again.
const Version = 2

// Reasons a file could not be examined.
var (
	// ErrTool reports that ffprobe is missing or must not run.
	ErrTool = errors.New("ffprobe is not available")
	// ErrTimeout reports a file that took too long.
	ErrTimeout = errors.New("the file could not be read in time")
	// ErrInvalid reports a file ffprobe does not understand.
	ErrInvalid = errors.New("the file is damaged or not a video")
	// ErrNoVideo reports a file without pictures.
	ErrNoVideo = errors.New("the file has no video track")
)

const (
	timeLimit   = 90 * time.Second
	outputLimit = 1 << 20
	maxTracks   = 200
	// The start of a file says enough about most of them. Everything read comes
	// over the network, so more is only requested if that was not enough.
	quickBytes = "2500000"
	quickTime  = "2000000"
	fullBytes  = "30000000"
	fullTime   = "20000000"
)

// Prober runs ffprobe.
type Prober struct {
	tool  string
	limit time.Duration
}

// New looks for ffprobe.
func New() *Prober {
	tool, _ := exec.LookPath("ffprobe")
	return &Prober{tool: tool, limit: timeLimit}
}

// Available reports whether files can be examined. As root ffprobe never runs.
func (p *Prober) Available() bool { return p.tool != "" && os.Geteuid() != 0 }

// Probe examines an open file.
func (p *Prober) Probe(ctx context.Context, f *os.File) (domain.Technical, error) {
	if !p.Available() {
		return domain.Technical{}, ErrTool
	}
	ctx, cancel := context.WithTimeout(ctx, p.limit)
	defer cancel()
	tech, err := p.run(ctx, f, quickBytes, quickTime)
	if err == nil && tech.Width == 0 || errors.Is(err, ErrNoVideo) {
		tech, err = p.run(ctx, f, fullBytes, fullTime)
	}
	return tech, err
}

// containers are the formats ffprobe may read, all of them for files with a known
// extension. Without this list it would follow a playlist that calls itself a
// movie to any other file.
const containers = "matroska,webm,mov,mp4,m4a,3gp,3g2,mj2,avi,mpegts,mpeg,mpegvideo,m4v,asf,flv,live_flv,ogg,mxf,h264,hevc"

const entries = "stream=codec_type,codec_name,profile,width,height,color_transfer,color_primaries,bit_rate,avg_frame_rate,bits_per_raw_sample,pix_fmt,field_order,channels,channel_layout" +
	":stream_disposition=attached_pic,timed_thumbnails,still_image,forced:stream_tags=language,BPS,BPS-eng:format=duration,bit_rate:stream_side_data=side_data_type"

func (p *Prober) run(ctx context.Context, f *os.File, bytesLimit, timeLimit string) (domain.Technical, error) {
	running, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(running, p.tool, "-v", "error", "-hide_banner", "-protocol_whitelist", "file", "-format_whitelist", containers, "-probesize", bytesLimit, "-analyzeduration", timeLimit,
		"-show_entries", entries, "-of", "json", "file:/dev/fd/3")
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = []string{} // it holds credentials
	cmd.Dir = "/"
	cmd.WaitDelay = 2 * time.Second
	restrict(cmd)
	out := &limited{limit: outputLimit, stop: stop}
	cmd.Stdout, cmd.Stderr = out, io.Discard
	// A process that waits for a dead drive cannot even be killed. Nobody waits for
	// it longer than the limit.
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		select {
		case err = <-done:
		case <-time.After(3 * time.Second):
			return domain.Technical{}, ended(ctx)
		}
	}
	switch {
	case out.full:
		return domain.Technical{}, ErrInvalid
	case ctx.Err() != nil:
		return domain.Technical{}, ended(ctx)
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist):
		return domain.Technical{}, ErrTool
	case err != nil:
		return domain.Technical{}, ErrInvalid
	}
	return Read(out.buf.Bytes())
}

func ended(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrTimeout
	}
	return ctx.Err()
}

// limited keeps the first bytes and ends the process if there are more.
type limited struct {
	buf   bytes.Buffer // not embedded, or its ReadFrom would replace Write
	limit int
	full  bool
	stop  func()
}

func (l *limited) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.limit {
		l.full = true
		l.stop()
		return 0, io.ErrShortWrite
	}
	return l.buf.Write(p)
}

type stream struct {
	Type        string `json:"codec_type"`
	Codec       string `json:"codec_name"`
	Profile     string `json:"profile"`
	Channels    int    `json:"channels"`
	Layout      string `json:"channel_layout"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Transfer    string `json:"color_transfer"`
	Primaries   string `json:"color_primaries"`
	BitRate     string `json:"bit_rate"`
	FrameRate   string `json:"avg_frame_rate"`
	Bits        string `json:"bits_per_raw_sample"`
	PixFmt      string `json:"pix_fmt"`
	FieldOrder  string `json:"field_order"`
	Disposition struct {
		Picture    int `json:"attached_pic"`
		Thumbnails int `json:"timed_thumbnails"`
		Still      int `json:"still_image"`
		Forced     int `json:"forced"`
	} `json:"disposition"`
	Tags map[string]string `json:"tags"`
	Side []struct {
		Type string `json:"side_data_type"`
	} `json:"side_data_list"`
}

// Read turns the answer of ffprobe into technical data.
func Read(answer []byte) (domain.Technical, error) {
	var out domain.Technical
	var result struct {
		Format struct {
			Duration string `json:"duration"`
			BitRate  string `json:"bit_rate"`
		} `json:"format"`
		Streams []stream `json:"streams"`
	}
	if json.Unmarshal(answer, &result) != nil {
		return out, ErrInvalid
	}
	video := false
	for _, s := range result.Streams {
		switch s.Type {
		case "video":
			// Covers are video tracks as well.
			if !video && s.Disposition.Picture == 0 && s.Disposition.Thumbnails == 0 && s.Disposition.Still == 0 {
				video = true
				readVideo(&out, s)
			}
		case "audio":
			if len(out.Audio) < maxTracks {
				out.Audio = append(out.Audio, domain.Track{Codec: word(s.Codec), Profile: word(s.Profile), Language: Language(s.Tags["language"]), Channels: min(max(s.Channels, 0), 64),
					Layout: word(s.Layout), Bitrate: bitrate(s), Atmos: atmos(s)})
			}
		case "subtitle":
			if len(out.Subtitles) < maxTracks {
				out.Subtitles = append(out.Subtitles, domain.Track{Codec: word(s.Codec), Language: Language(s.Tags["language"]), Forced: s.Disposition.Forced != 0})
			}
		}
	}
	if !video {
		return domain.Technical{}, ErrNoVideo
	}
	if d, err := strconv.ParseFloat(result.Format.Duration, 64); err == nil && d > 0 && d < 1e7 {
		out.Duration = math.Round(d*10) / 10
	}
	out.Bitrate = positive(result.Format.BitRate)
	return out, nil
}

func readVideo(out *domain.Technical, s stream) {
	out.Codec, out.Width, out.Height = word(s.Codec), max(s.Width, 0), max(s.Height, 0)
	out.VideoBitrate = bitrate(s)
	out.Interlaced = slices.Contains([]string{"tt", "bb", "tb", "bt"}, s.FieldOrder)
	num, den, _ := strings.Cut(s.FrameRate, "/")
	if n, d := positive(num), positive(den); n > 0 && d > 0 && n/d <= 1000 {
		out.FPS = math.Round(1000*float64(n)/float64(d)) / 1000
	}
	out.BitDepth = depth(s.Bits)
	if m := planar.FindStringSubmatch(s.PixFmt); out.BitDepth == 0 && m != nil {
		out.BitDepth = 8
		if m[1] != "" {
			out.BitDepth = depth(m[1])
		}
	}
	out.Range = dynamicRange(s, out.BitDepth)
}

var planar = regexp.MustCompile(`^(?:yuva?j?(?:420|422|444|440|411|410)p|p0)(?:(9|10|12|14|16)(?:le|be)?)?$`)

func dynamicRange(s stream, depth int) string {
	for _, side := range s.Side {
		if strings.Contains(strings.ToLower(side.Type), "dovi") {
			return domain.RangeDV
		}
	}
	switch s.Transfer {
	case "smpte2084":
		return domain.RangePQ
	case "arib-std-b67":
		return domain.RangeHLG
	case "", "unknown", "reserved":
		// High dynamic range has to be declared, otherwise players show it wrong. Only
		// its wide colors without a declaration remain doubtful.
		if s.Primaries == "bt2020" || (depth == 0 && s.Primaries == "") {
			return ""
		}
	}
	return domain.RangeSDR
}

func atmos(s stream) bool {
	if strings.Contains(strings.ToLower(s.Profile), "atmos") {
		return true
	}
	return slices.ContainsFunc(s.Side, func(side struct {
		Type string `json:"side_data_type"`
	}) bool {
		return strings.Contains(strings.ToLower(side.Type), "atmos")
	})
}

func positive(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// depth reads the bits per color.
func depth(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 64 {
		return 0
	}
	return n
}

func bitrate(s stream) int64 {
	for _, v := range []string{s.BitRate, s.Tags["BPS"], s.Tags["BPS-eng"]} {
		if n := positive(v); n > 0 {
			return n
		}
	}
	return 0
}

// word bounds a text from the file. It is shown and compared, nothing else.
func word(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, s)
	return s[:min(len(s), 40)]
}

var languages = map[string]string{"deu": "de", "ger": "de", "eng": "en", "fra": "fr", "fre": "fr", "spa": "es", "ita": "it", "jpn": "ja", "por": "pt", "rus": "ru", "zho": "zh",
	"chi": "zh", "kor": "ko", "nld": "nl", "dut": "nl", "pol": "pl", "tur": "tr", "swe": "sv", "dan": "da", "nor": "no", "nob": "no", "fin": "fi", "ces": "cs", "cze": "cs",
	"hun": "hu", "ell": "el", "gre": "el", "ara": "ar", "heb": "he", "hin": "hi", "tha": "th", "vie": "vi", "ukr": "uk", "ron": "ro", "rum": "ro", "bul": "bg", "hrv": "hr",
	"srp": "sr", "slk": "sk", "slo": "sk", "slv": "sl", "isl": "is", "ice": "is", "ind": "id", "fas": "fa", "per": "fa"}

var code = regexp.MustCompile(`^[a-z]{2,3}$`)

// Language shortens the code of a language to two letters. Unknown languages are
// empty.
func Language(tag string) string {
	tag, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
	if short, ok := languages[tag]; ok {
		return short
	}
	if !code.MatchString(tag) || tag == "und" || tag == "zxx" || tag == "mul" || tag == "mis" {
		return ""
	}
	return tag
}
