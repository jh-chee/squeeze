package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Folder struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type Video struct {
	Path           string     `json:"path"`
	Name           string     `json:"name"`
	Directory      string     `json:"directory"`
	Size           int64      `json:"size"`
	Duration       float64    `json:"duration"`
	BytesPerSecond float64    `json:"bytesPerSecond"`
	Width          int        `json:"width"`
	Height         int        `json:"height"`
	Codec          string     `json:"codec"`
	Bitrate        int64      `json:"bitrate"`
	FPS            float64    `json:"fps"`
	ModifiedAt     time.Time  `json:"modifiedAt"`
	IndexStatus    string     `json:"indexStatus,omitempty"`
	OutputGrewAt   *time.Time `json:"outputGrewAt,omitempty"`
	OutputGrewNote string     `json:"outputGrewNote,omitempty"`
}

type ScanResult struct {
	Path       string        `json:"path"`
	Videos     []Video       `json:"videos"`
	Warnings   []string      `json:"warnings,omitempty"`
	Problems   []ScanProblem `json:"problems,omitempty"`
	Discovered int           `json:"discovered"`
	Probed     int           `json:"probed"`
	Reused     int           `json:"reused"`
}

// ScanProblem is a file the scan found but ffprobe could not read.
type ScanProblem struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

var ffmpegLogPrefix = regexp.MustCompile(`^\[[^\]]+ @ 0x[0-9a-fA-F]+\]\s*`)

// probeReason turns ffprobe's stderr into a short reason without FFmpeg's
// "[demuxer @ 0x...]" prefixes or the file's absolute path.
func probeReason(err error, abs string) string {
	seen := make(map[string]bool)
	lines := make([]string, 0, 3)
	for _, line := range strings.Split(strings.TrimPrefix(err.Error(), "ffprobe: "), "\n") {
		line = ffmpegLogPrefix.ReplaceAllString(strings.TrimSpace(line), "")
		line = strings.TrimPrefix(line, abs+": ")
		line = strings.TrimSpace(strings.ReplaceAll(line, abs, filepath.Base(abs)))
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		if lines = append(lines, line); len(lines) == 3 {
			break
		}
	}
	if len(lines) == 0 {
		return "ffprobe could not read the file"
	}
	return strings.Join(lines, "; ")
}

var videoExtensions = map[string]struct{}{
	".3g2": {}, ".3gp": {}, ".asf": {}, ".avi": {}, ".divx": {}, ".f4v": {},
	".flv": {}, ".m2ts": {}, ".m4v": {}, ".mkv": {}, ".mov": {}, ".mp4": {},
	".mpe": {}, ".mpeg": {}, ".mpg": {}, ".mts": {}, ".mxf": {}, ".ogv": {},
	".rm": {}, ".rmvb": {}, ".ts": {}, ".vob": {}, ".webm": {}, ".wmv": {},
}

func isVideoCandidate(path string) bool {
	_, ok := videoExtensions[strings.ToLower(filepath.Ext(path))]
	return ok
}

type ffprobeOutput struct {
	Streams []struct {
		CodecName    string `json:"codec_name"`
		Width        int    `json:"width"`
		Height       int    `json:"height"`
		AvgFrameRate string `json:"avg_frame_rate"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
		Size     string `json:"size"`
		Bitrate  string `json:"bit_rate"`
	} `json:"format"`
}

func probeVideo(ctx context.Context, abs, relative string, info os.FileInfo) (Video, error) {
	cmd := exec.CommandContext(
		ctx,
		"ffprobe",
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height,avg_frame_rate:format=duration,size,bit_rate",
		"-of", "json",
		abs,
	)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return Video{}, fmt.Errorf("ffprobe: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return Video{}, fmt.Errorf("ffprobe: %w", err)
	}
	var data ffprobeOutput
	if err := json.Unmarshal(output, &data); err != nil {
		return Video{}, fmt.Errorf("decode ffprobe output: %w", err)
	}
	if len(data.Streams) == 0 {
		return Video{}, errors.New("no video stream")
	}

	duration, _ := strconv.ParseFloat(data.Format.Duration, 64)
	size := info.Size()
	if parsed, err := strconv.ParseInt(data.Format.Size, 10, 64); err == nil && parsed > 0 {
		size = parsed
	}
	bitrate, _ := strconv.ParseInt(data.Format.Bitrate, 10, 64)
	stream := data.Streams[0]
	fps := parseRatio(stream.AvgFrameRate)
	density := float64(0)
	if duration > 0 {
		density = float64(size) / duration
	}
	return Video{
		Path:           filepath.ToSlash(relative),
		Name:           filepath.Base(relative),
		Directory:      filepath.ToSlash(filepath.Dir(relative)),
		Size:           size,
		Duration:       duration,
		BytesPerSecond: density,
		Width:          stream.Width,
		Height:         stream.Height,
		Codec:          stream.CodecName,
		Bitrate:        bitrate,
		FPS:            fps,
		ModifiedAt:     info.ModTime(),
	}, nil
}

// MediaInfo is the full ffprobe view of one file, read on demand for the
// details panel; the library index keeps only the fields it sorts and filters on.
type MediaInfo struct {
	Format   string        `json:"format"`
	Duration float64       `json:"duration"`
	Size     int64         `json:"size"`
	Bitrate  int64         `json:"bitrate"`
	Streams  []MediaStream `json:"streams"`
}

type MediaStream struct {
	Index         int     `json:"index"`
	Type          string  `json:"type"`
	Codec         string  `json:"codec"`
	CodecLong     string  `json:"codecLong,omitempty"`
	Profile       string  `json:"profile,omitempty"`
	Tag           string  `json:"tag,omitempty"`
	Bitrate       int64   `json:"bitrate,omitempty"`
	Language      string  `json:"language,omitempty"`
	Title         string  `json:"title,omitempty"`
	Width         int     `json:"width,omitempty"`
	Height        int     `json:"height,omitempty"`
	FPS           float64 `json:"fps,omitempty"`
	PixelFormat   string  `json:"pixelFormat,omitempty"`
	BitDepth      int     `json:"bitDepth,omitempty"`
	ColorSpace    string  `json:"colorSpace,omitempty"`
	ColorTransfer string  `json:"colorTransfer,omitempty"`
	ColorPrims    string  `json:"colorPrimaries,omitempty"`
	SampleRate    int     `json:"sampleRate,omitempty"`
	Channels      int     `json:"channels,omitempty"`
	ChannelLayout string  `json:"channelLayout,omitempty"`
}

func probeMediaInfo(ctx context.Context, abs string) (MediaInfo, error) {
	output, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_format", "-show_streams", "-of", "json", abs).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return MediaInfo{}, fmt.Errorf("ffprobe: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return MediaInfo{}, fmt.Errorf("ffprobe: %w", err)
	}
	var data struct {
		Streams []struct {
			Index            int               `json:"index"`
			CodecType        string            `json:"codec_type"`
			CodecName        string            `json:"codec_name"`
			CodecLongName    string            `json:"codec_long_name"`
			Profile          string            `json:"profile"`
			CodecTagString   string            `json:"codec_tag_string"`
			BitRate          string            `json:"bit_rate"`
			Width            int               `json:"width"`
			Height           int               `json:"height"`
			AvgFrameRate     string            `json:"avg_frame_rate"`
			PixFmt           string            `json:"pix_fmt"`
			BitsPerRawSample string            `json:"bits_per_raw_sample"`
			ColorSpace       string            `json:"color_space"`
			ColorTransfer    string            `json:"color_transfer"`
			ColorPrimaries   string            `json:"color_primaries"`
			SampleRate       string            `json:"sample_rate"`
			Channels         int               `json:"channels"`
			ChannelLayout    string            `json:"channel_layout"`
			Tags             map[string]string `json:"tags"`
		} `json:"streams"`
		Format struct {
			FormatLongName string `json:"format_long_name"`
			Duration       string `json:"duration"`
			Size           string `json:"size"`
			BitRate        string `json:"bit_rate"`
		} `json:"format"`
	}
	if err := json.Unmarshal(output, &data); err != nil {
		return MediaInfo{}, fmt.Errorf("decode ffprobe output: %w", err)
	}
	info := MediaInfo{Format: data.Format.FormatLongName, Streams: make([]MediaStream, 0, len(data.Streams))}
	info.Duration, _ = strconv.ParseFloat(data.Format.Duration, 64)
	info.Size, _ = strconv.ParseInt(data.Format.Size, 10, 64)
	info.Bitrate, _ = strconv.ParseInt(data.Format.BitRate, 10, 64)
	for _, raw := range data.Streams {
		stream := MediaStream{
			Index:         raw.Index,
			Type:          raw.CodecType,
			Codec:         raw.CodecName,
			CodecLong:     raw.CodecLongName,
			Profile:       raw.Profile,
			Language:      raw.Tags["language"],
			Title:         raw.Tags["title"],
			Width:         raw.Width,
			Height:        raw.Height,
			PixelFormat:   raw.PixFmt,
			ColorSpace:    raw.ColorSpace,
			ColorTransfer: raw.ColorTransfer,
			ColorPrims:    raw.ColorPrimaries,
			Channels:      raw.Channels,
			ChannelLayout: raw.ChannelLayout,
		}
		// MP4 reports codec tags such as "avc1"; Matroska reports "[0][0][0][0]".
		if !strings.HasPrefix(raw.CodecTagString, "[") {
			stream.Tag = raw.CodecTagString
		}
		// Matroska stores per-stream bitrate only in the BPS tag.
		stream.Bitrate, _ = strconv.ParseInt(raw.BitRate, 10, 64)
		if stream.Bitrate == 0 {
			stream.Bitrate, _ = strconv.ParseInt(raw.Tags["BPS"], 10, 64)
		}
		stream.BitDepth, _ = strconv.Atoi(raw.BitsPerRawSample)
		if stream.BitDepth == 0 && raw.CodecType == "video" {
			stream.BitDepth = pixelFormatBitDepth(raw.PixFmt)
		}
		stream.SampleRate, _ = strconv.Atoi(raw.SampleRate)
		if raw.CodecType == "video" {
			stream.FPS = parseRatio(raw.AvgFrameRate)
		}
		info.Streams = append(info.Streams, stream)
	}
	return info, nil
}

var (
	highBitPixelFormat  = regexp.MustCompile(`^(?:yuva?\d{3}p|gbra?p|gray|p[024])(9|10|12|14|16)(?:le|be)$`)
	eightBitPixelFormat = regexp.MustCompile(`^(?:yuva?j?\d{3}p|nv(?:12|16|21|24|42)|gbra?p|gray|yuyv422|uyvy422|rgb24|bgr24)$`)
)

// pixelFormatBitDepth derives the bit depth from the pixel format, because
// ffprobe reports no bits_per_raw_sample for some codecs such as HEVC.
func pixelFormatBitDepth(format string) int {
	if match := highBitPixelFormat.FindStringSubmatch(format); match != nil {
		depth, _ := strconv.Atoi(match[1])
		return depth
	}
	if eightBitPixelFormat.MatchString(format) {
		return 8
	}
	return 0
}

func parseRatio(raw string) float64 {
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		value, _ := strconv.ParseFloat(raw, 64)
		return value
	}
	numerator, _ := strconv.ParseFloat(parts[0], 64)
	denominator, _ := strconv.ParseFloat(parts[1], 64)
	if denominator == 0 {
		return 0
	}
	return math.Round((numerator/denominator)*100) / 100
}

// grownElsewhere returns the "got bigger" marks recorded under other
// libraries, keyed by the path of the same file in box.
func (s *Server) grownElsewhere(ctx context.Context, box *sandbox) (map[string]grownMark, error) {
	marks, err := s.store.grownMarks(ctx, box.root)
	if err != nil {
		return nil, err
	}
	library := savedLibraries(box)
	grown := make(map[string]grownMark, len(marks))
	for _, mark := range marks {
		from := library(mark.Root)
		if from == nil {
			continue
		}
		if path, ok := box.convertLibraryPath(from, mark.Path); ok {
			if _, newer := grown[path]; !newer {
				grown[path] = mark
			}
		}
	}
	return grown, nil
}

func listFolders(box *sandbox, relative string) ([]Folder, string, error) {
	if box.isLibraryRoot(relative) {
		folders := make([]Folder, len(box.folders))
		for index, folder := range box.folders {
			folders[index] = Folder{Name: folder.name, Path: folder.name}
		}
		return folders, ".", nil
	}
	abs, clean, err := box.resolve(relative)
	if err != nil {
		return nil, "", err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, "", err
	}
	folders := make([]Folder, 0)
	for _, entry := range entries {
		if entry.Name() != squeezeTrashDirectory && entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
			path := filepath.ToSlash(filepath.Join(filepath.FromSlash(clean), entry.Name()))
			folders = append(folders, Folder{Name: entry.Name(), Path: path})
		}
	}
	sort.Slice(folders, func(i, j int) bool {
		return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name)
	})
	return folders, clean, nil
}

func (s *Server) scan(ctx context.Context, box *sandbox, relative string, recursive bool) (ScanResult, error) {
	startedAt := time.Now()
	type walkRoot struct {
		abs    string
		folder *sandboxFolder
	}
	var (
		walkRoots []walkRoot
		clean     = "."
	)
	if box.isLibraryRoot(relative) {
		for index := range box.folders {
			walkRoots = append(walkRoots, walkRoot{abs: box.folders[index].root, folder: &box.folders[index]})
		}
	} else {
		abs, resolved, err := box.resolve(relative)
		if err != nil {
			return ScanResult{}, err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return ScanResult{}, err
		}
		if !info.IsDir() {
			return ScanResult{}, errors.New("scan path is not a directory")
		}
		folder, _, err := box.split(relative)
		if err != nil {
			return ScanResult{}, err
		}
		walkRoots = append(walkRoots, walkRoot{abs: abs, folder: folder})
		clean = resolved
	}

	type candidate struct {
		abs      string
		relative string
		info     os.FileInfo
	}
	candidates := make([]candidate, 0)
	for _, walk := range walkRoots {
		abs, folder := walk.abs, walk.folder
		walkErr := filepath.WalkDir(abs, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				if path != abs && entry.Name() == squeezeTrashDirectory {
					return filepath.SkipDir
				}
				if path != abs && !recursive {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() || !isVideoCandidate(path) {
				return nil
			}
			entryInfo, err := entry.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(folder.root, path)
			if err != nil {
				return err
			}
			candidates = append(candidates, candidate{abs: path, relative: folder.relative(filepath.ToSlash(rel)), info: entryInfo})
			return nil
		})
		if walkErr != nil {
			return ScanResult{}, walkErr
		}
	}

	index, err := s.store.mediaIndex(ctx, box.root)
	if err != nil {
		return ScanResult{}, err
	}
	result := ScanResult{
		Path:       clean,
		Videos:     make([]Video, 0, len(candidates)),
		Discovered: len(candidates),
	}
	toProbe := make([]candidate, 0, len(candidates))
	probeStatus := make(map[string]string, len(candidates))
	for _, item := range candidates {
		cached, ok := index[item.relative]
		if ok && cached.Size == item.info.Size() && cached.ModifiedAt.UnixNano() == item.info.ModTime().UnixNano() {
			cached.ModifiedAt = item.info.ModTime()
			cached.IndexStatus = "unchanged"
			result.Videos = append(result.Videos, cached)
			result.Reused++
		} else {
			if ok {
				probeStatus[item.relative] = "changed"
			} else {
				probeStatus[item.relative] = "new"
			}
			toProbe = append(toProbe, item)
		}
	}
	result.Probed = len(toProbe)
	var (
		mu          sync.Mutex
		wg          sync.WaitGroup
		work        = make(chan candidate)
		workers     = 4
		warnings    []string
		problems    []ScanProblem
		probeErrors = make(map[string]string)
	)
	if len(toProbe) < workers {
		workers = len(toProbe)
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range work {
				probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				video, probeErr := probeVideo(probeCtx, item.abs, item.relative, item.info)
				if probeErr != nil && errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
					probeErr = errors.New("ffprobe timed out after 30s")
				}
				cancel()
				mu.Lock()
				if probeErr != nil {
					problem := ScanProblem{Path: filepath.ToSlash(item.relative), Reason: probeReason(probeErr, item.abs)}
					problems = append(problems, problem)
					warnings = append(warnings, problem.Path+": "+problem.Reason)
					probeErrors[item.relative] = probeErr.Error()
				} else {
					video.IndexStatus = probeStatus[item.relative]
					result.Videos = append(result.Videos, video)
				}
				mu.Unlock()
			}
		}()
	}
	for _, item := range toProbe {
		select {
		case work <- item:
		case <-ctx.Done():
			close(work)
			wg.Wait()
			return ScanResult{}, ctx.Err()
		}
	}
	close(work)
	wg.Wait()
	sort.Slice(result.Videos, func(i, j int) bool {
		return strings.ToLower(result.Videos[i].Path) < strings.ToLower(result.Videos[j].Path)
	})
	sort.Strings(warnings)
	sort.Slice(problems, func(i, j int) bool { return problems[i].Path < problems[j].Path })
	result.Warnings = warnings
	result.Problems = problems
	grown, err := s.grownElsewhere(ctx, box)
	if err != nil {
		return ScanResult{}, err
	}
	for _, item := range candidates {
		if mark, ok := grown[item.relative]; ok && (mark.Size != item.info.Size() || mark.ModifiedAt != item.info.ModTime().UnixNano()) {
			delete(grown, item.relative)
		}
	}
	for index := range result.Videos {
		video := &result.Videos[index]
		if mark, ok := grown[video.Path]; ok && video.OutputGrewAt == nil {
			video.OutputGrewAt = &mark.GrewAt
			video.OutputGrewNote = mark.Note
		}
	}
	videoByPath := make(map[string]Video, len(result.Videos))
	for _, video := range result.Videos {
		videoByPath[video.Path] = video
	}
	probedPaths := make(map[string]bool, len(toProbe))
	for _, item := range toProbe {
		probedPaths[item.relative] = true
	}
	files := make([]scannedFile, 0, len(candidates))
	for _, item := range candidates {
		record := scannedFile{
			Path:       item.relative,
			Name:       filepath.Base(item.relative),
			Directory:  filepath.ToSlash(filepath.Dir(item.relative)),
			Extension:  strings.ToLower(filepath.Ext(item.relative)),
			Size:       item.info.Size(),
			ModifiedAt: item.info.ModTime(),
			Probed:     probedPaths[item.relative],
			ProbeError: probeErrors[item.relative],
		}
		if video, ok := videoByPath[item.relative]; ok {
			videoCopy := video
			record.Video = &videoCopy
		}
		files = append(files, record)
	}
	if err := s.store.saveScan(
		ctx,
		box.root,
		clean,
		recursive,
		files,
		result.Probed,
		result.Reused,
		len(warnings),
		startedAt,
	); err != nil {
		return ScanResult{}, err
	}
	return result, nil
}
