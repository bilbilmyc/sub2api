package openaivideo

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videorelay"
)

// One Downloader per gateway. The byte reservation outlives the GET and
// covers all attempts on a request, including waiting for an upstream slot.
type Downloader struct {
	hosts      []string
	groups     []int64
	dir        string
	httpClient *http.Client
	relay      *videorelay.Client
	mu         sync.Mutex
	total      downloadUsage
	relaySlots chan struct{}
	users      map[int64]downloadUsage
}
type downloadUsage struct {
	active int
	bytes  int64
}

func NewDownloader(hosts []string, groups []int64, dir string) *Downloader {
	d := &Downloader{relaySlots: make(chan struct{}, DefaultMaxActiveReads), dir: dir, groups: groups, users: make(map[int64]downloadUsage)}
	for _, host := range hosts {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			d.hosts = append(d.hosts, host)
		}
	}
	d.httpClient = d.client()
	return d
}

// SetRelay is only called during handler construction.
func (d *Downloader) SetRelay(client *videorelay.Client) { d.relay = client }

// AllowsOpenAIGroup requires a group validated against the authenticated key.
// The original explicit list remains mandatory for unsigned TOS access.
func (d *Downloader) AllowsOpenAIGroup(id int64) bool {
	return d != nil && id > 0 && len(d.groups) > 0 &&
		(slices.Contains(d.groups, id) || d.relay.AllOpenAIGroups())
}

func (d *Downloader) allowsIAM(u *url.URL, id int64) bool {
	return slices.Contains(d.groups, id) && d.relay.AllowsIAMUpload(u, id)
}

func (d *Downloader) reserve(uid int64) *DownloadError {
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.users[uid]
	if uid <= 0 || u.active >= 2 || u.bytes+DefaultMaxFileBytes > 64<<20 {
		return userQuota
	}
	if d.total.active >= 8 || d.total.bytes+DefaultMaxFileBytes > 256<<20 {
		return globalQuota
	}
	d.total.active++
	d.total.bytes += DefaultMaxFileBytes
	u.active++
	u.bytes += DefaultMaxFileBytes
	d.users[uid] = u
	return nil
}

func (d *Downloader) release(uid int64, active int, size int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.total.active -= active
	d.total.bytes -= size
	u := d.users[uid]
	u.active -= active
	u.bytes -= size
	if u.bytes == 0 {
		delete(d.users, uid)
	} else {
		d.users[uid] = u
	}
}

// Download fetches once before account selection. Its caller must defer the
// returned release until the last upstream request has completed.
func (d *Downloader) Download(ctx context.Context, uid int64, input *URLInput) (Source, func(), *DownloadError) {
	if d == nil || input == nil {
		return Source{}, nil, invalidURL
	}
	useRelay := d.relay.Allows(input.target)
	if input.relayGroupID != 0 {
		if !d.AllowsOpenAIGroup(input.relayGroupID) || (!d.allowsIAM(input.target, input.relayGroupID) && !d.relay.AllowsPublic(input.target, input.relayGroupID)) {
			return Source{}, nil, invalidURL
		}
		useRelay = true
	}
	if !useRelay && (d.relay.PublicEnabled() || !d.allowedURL(input.target)) {
		return Source{}, nil, invalidURL
	}
	// Relayed transfers run on veFaaS and do not hold local MP4 storage.
	// The shared video admission limits apply before this point.
	// A rejected source must never fall back to a local download.
	if useRelay {
		if uid <= 0 {
			return Source{}, nil, userQuota
		}
		select {
		case d.relaySlots <- struct{}{}:
		default:
			return Source{}, nil, globalQuota
		}
		release := sync.OnceFunc(func() { <-d.relaySlots })
		if len(d.groups) == 0 {
			release()
			return Source{}, nil, invalidURL
		}
		object, err := d.relay.InspectForGroup(ctx, input.target, input.relayGroupID)
		if err != nil {
			release()
			switch {
			case errors.Is(err, videorelay.ErrSource):
				return Source{}, nil, &DownloadError{400, "invalid_video_source", "Video source is not an accessible MP4"}
			case errors.Is(err, videorelay.ErrLarge):
				return Source{}, nil, &DownloadError{413, "file_too_large", "Video size rejected by the transfer service"}
			case errors.Is(err, videorelay.ErrStorage):
				return Source{}, nil, &DownloadError{http.StatusInsufficientStorage, "video_relay_storage", "Insufficient temporary storage in the video relay"}
			default:
				return Source{}, nil, &DownloadError{502, "video_relay_unavailable", "Video relay preflight failed"}
			}
		}
		return Source{relay: object, Size: object.Size()}, release, nil
	}
	if failure := d.reserve(uid); failure != nil {
		return Source{}, nil, failure
	}
	file, err := os.CreateTemp(d.dir, "sub2-video-*.mp4")
	if err != nil {
		d.release(uid, 1, DefaultMaxFileBytes)
		return Source{}, nil, storageError
	}
	// Unlink the private file immediately on Unix. An open descriptor suffices
	// for all readers and even an abrupt process exit reclaims the storage.
	unlinked := os.Remove(file.Name()) == nil
	closeFile := func() {
		_ = file.Close()
		if !unlinked {
			_ = os.Remove(file.Name())
		}
	}
	source, failure := d.fetch(ctx, input, file)
	if failure != nil {
		closeFile()
		d.release(uid, 1, DefaultMaxFileBytes)
		return Source{}, nil, failure
	}
	// Charge at least 1 MiB so very small files cannot exhaust descriptors.
	held := max(source.Size, 1<<20)
	d.release(uid, 1, DefaultMaxFileBytes-held)
	return source, sync.OnceFunc(func() { closeFile(); d.release(uid, 0, held) }), nil
}

func fetchFailure(ctx context.Context, err error) *DownloadError {
	if errors.Is(err, errBlockedAddress) {
		return invalidURL
	}
	var timeout net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return downloadTimeout
	}
	var disk *os.PathError
	if errors.As(err, &disk) {
		return storageError
	}
	return downloadFailed
}

func (d *Downloader) fetch(ctx context.Context, input *URLInput, file *os.File) (Source, *DownloadError) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, input.target.String(), nil)
	if err != nil {
		return Source{}, invalidURL
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return Source{}, fetchFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Source{}, downloadFailed
	}
	if resp.ContentLength > DefaultMaxFileBytes {
		return Source{}, tooLarge
	}
	n, err := io.Copy(file, io.LimitReader(resp.Body, DefaultMaxFileBytes))
	if err != nil {
		return Source{}, fetchFailure(ctx, err)
	}
	if n == DefaultMaxFileBytes {
		var extra [1]byte
		if more, readErr := io.ReadFull(resp.Body, extra[:]); more != 0 {
			return Source{}, tooLarge
		} else if readErr != io.EOF {
			return Source{}, fetchFailure(ctx, readErr)
		}
	}
	if ctx.Err() != nil {
		return Source{}, fetchFailure(ctx, ctx.Err())
	}
	source := Source{reader: file, Size: n}
	if err := source.validateMP4(); err != nil {
		return Source{}, invalidMP4
	}
	return source, nil
}
