package openaivideo

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// URLInput never goes into the request context or the inference payload.
// ID binds the rewritten reference to this request only, not to the Files store.
type URLInput struct {
	ID     string
	target *url.URL
	// Bound by the authenticated API key, never by a field in the request.
	relayGroupID int64
}

// Kind exposes the transport category without retaining a source URL.
func (in *URLInput) Kind() string {
	if in == nil || in.target == nil {
		return "file"
	}
	if !isTOS(in.target) {
		return "public"
	}
	if in.target.RawQuery != "" {
		return "signed"
	}
	return "private"
}

// DownloadError contains only public constants. Never wrap errors containing
// signed URLs, private IPs, local paths, upstream error bodies or credentials.
type DownloadError struct {
	Status  int
	Code    string
	Message string
}

var (
	invalidURL      = &DownloadError{400, "invalid_video_url", "Expected one allowed HTTPS video_url, without file_id"}
	disabledURL     = &DownloadError{403, "video_url_disabled", "URL video input is not enabled for this group"}
	downloadFailed  = &DownloadError{400, "video_download_failed", "Could not download the video"}
	downloadTimeout = &DownloadError{504, "video_download_timeout", "Video download timed out"}
	storageError    = &DownloadError{500, "video_temp_storage_error", "Temporary video storage is unavailable"}
	tooLarge        = &DownloadError{413, "file_too_large", "Video exceeds the 32 MiB limit"}
	invalidMP4      = &DownloadError{400, "invalid_file_format", "Expected an MP4 file containing a video track"}
	userQuota       = &DownloadError{429, "video_download_quota_exceeded", "User video download limit reached"}
	globalQuota     = &DownloadError{503, "video_download_capacity_exceeded", "Video download capacity reached"}
)

// Keep unrelated large requests, including escaped Unicode text, on the
// ordinary path. JSON permits ASCII keys to be written with Unicode escapes.
var escapedURLKey = regexp.MustCompile(`(?i)"(?:v|\\u0076)(?:i|\\u0069)(?:d|\\u0064)(?:e|\\u0065)(?:o|\\u006f)(?:_|\\u005f)(?:u|\\u0075)(?:r|\\u0072)(?:l|\\u006c)"[[:space:]]*:`)

func hasURLKey(body []byte) bool {
	return bytes.Contains(body, []byte(`"video_url"`)) || (bytes.Contains(body, unicodeASCIIEscapeMarkerBytes) && escapedURLKey.Match(body))
}

func isTOS(u *url.URL) bool {
	h := strings.ToLower(u.Hostname())
	return strings.Contains(h, ".tos-") && (strings.HasSuffix(h, ".ivolces.com") || strings.HasSuffix(h, ".volces.com"))
}

// Prepare does no network I/O. Replace the whole reference before auditing,
// session hashing and upstream routing. Use the existing server-mode validator
// on the sanitized payload so both inputs share the same tool restrictions.
func (d *Downloader) Prepare(body []byte, groupID *int64) ([]byte, *URLInput, *DownloadError) {
	if !MayContainVideoReference(body) || !hasURLKey(body) {
		return body, nil, nil
	}
	if len(body) > maxVideoRequestBodyBytes || !jsontext.Value(body).IsValid() {
		return nil, nil, invalidURL
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, nil, invalidURL
	}
	messages, _ := doc["input"].([]any)
	var input *URLInput
	for _, item := range messages {
		msg, _ := item.(map[string]any)
		parts, _ := msg["content"].([]any)
		for i, raw := range parts {
			part, _ := raw.(map[string]any)
			value, hasURL := part["video_url"]
			if !hasURL {
				continue
			}
			if input != nil || len(part) != 3 || part["type"] != "input_video_reference" || part["execution"] != "server" {
				return nil, nil, invalidURL
			}
			if d == nil || (len(d.groups) > 0 && (groupID == nil || !d.AllowsOpenAIGroup(*groupID))) {
				return nil, nil, disabledURL
			}
			link, _ := value.(string)
			if len(link) == 0 || len(link) > 8192 || strings.Contains(link, "#") {
				return nil, nil, invalidURL
			}
			u, err := url.Parse(link)
			if err != nil {
				return nil, nil, invalidURL
			}
			input = &URLInput{ID: "file-" + uuid.NewString(), target: u}
			if d.relay.PublicEnabled() && !isTOS(u) {
				if len(d.groups) == 0 || groupID == nil {
					return nil, nil, disabledURL
				}
				if !d.relay.AllowsPublic(u, *groupID) {
					return nil, nil, invalidURL
				}
				input.relayGroupID = *groupID
			} else if !d.allowedURL(u) && !d.relay.Allows(u) {
				if d.relay == nil || !isTOS(u) || u.RawQuery != "" || u.ForceQuery {
					return nil, nil, invalidURL
				}
				if groupID == nil || !d.allowsIAM(u, *groupID) {
					return nil, nil, &DownloadError{http.StatusForbidden, "video_iam_denied", "Unsigned video access is not allowed for this group and source"}
				}
				input.relayGroupID = *groupID
			}
			parts[i] = map[string]string{"type": "input_video_reference", "execution": "server", "file_id": input.ID}
		}
	}
	if input == nil {
		return body, nil, nil
	}
	clean, err := json.Marshal(doc)
	if err != nil {
		return nil, nil, invalidURL
	}
	id, matched, err := Reference(clean)
	if !matched || err != nil || id != input.ID {
		return nil, nil, &DownloadError{http.StatusBadRequest, "invalid_request_error", "video_url requires one server video_read tool and one non-streaming user video"}
	}
	return clean, input, nil
}
