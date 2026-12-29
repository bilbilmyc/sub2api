package openaivideo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const videoLink = "https://cdn.example.org/asset?token=secret123"

type cdnTransport func(*http.Request) (*http.Response, error)

func (f cdnTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func withURL(link string) []byte {
	return []byte(strings.Replace(requestBody, `"file_id":"file-control"`, `"video_url":"`+link+`"`, 1))
}
func testInput(t *testing.T, d *Downloader) *URLInput {
	t.Helper()
	group := int64(42)
	clean, input, failure := d.Prepare(withURL(videoLink), &group)
	require.Nil(t, failure)
	require.NotNil(t, input)
	require.NotContains(t, string(clean), "secret123")
	require.NotContains(t, string(clean), "video_url")
	id, matched, err := Reference(clean)
	require.NoError(t, err)
	require.True(t, matched)
	require.Equal(t, input.ID, id)
	return input
}

func TestVideoURLPolicy(t *testing.T) {
	d := NewDownloader([]string{"CDN.example.org"}, []int64{42}, "")
	testInput(t, d)
	_, _, failure := d.Prepare(withURL(videoLink), nil)
	require.Equal(t, disabledURL, failure)
	group := int64(42)
	for _, v := range []string{"http://cdn.example.org/a", "https://cdn.example.org:8080/a", "https://cdn.example.org/a#secret", "https://user@cdn.example.org/a", "https://cdn.example.org.invalid/a", "https://cdn.example.org./a", "https://wrong.example.org/a", ""} {
		_, _, failure = d.Prepare(withURL(v), &group)
		require.Equal(t, invalidURL, failure)
	}
	_, _, failure = NewDownloader(nil, nil, "").Prepare(withURL(videoLink), nil)
	require.Equal(t, invalidURL, failure)
	d = NewDownloader([]string{"*"}, nil, "")
	for _, host := range []string{"localhost", "[::1]", "[::ffff:127.0.0.1]", "169.254.169.254", "100.100.100.200", "10.0.0.1", "[fc00::1]", "127.0.0.1", "[2001:db8::1]", "168.63.129.16"} {
		_, _, failure = d.Prepare(withURL("https://"+host+"/a"), nil)
		require.Equal(t, invalidURL, failure, host)
	}
	raw := string(withURL(videoLink))
	for _, b := range []string{
		strings.Replace(raw, `"video_url":`, `"video_url":null,"video_url":`, 1),
		strings.Replace(raw, `"video_url":`, `"file_id":null,"video_url":`, 1),
		strings.Replace(raw, `"tools":`, `"background":true,"tools":`, 1),
		strings.Replace(raw, `"tools":`, `"previous_response_id":"p","tools":`, 1),
		strings.Replace(raw, `"tools":`, `"tools":null,"tools":`, 1),
	} {
		_, _, failure = d.Prepare([]byte(b), nil)
		require.NotNil(t, failure)
	}
	escaped := strings.Replace(raw, `"video_url"`, `"video_\u0075rl"`, 1)
	clean, ref, failure := d.Prepare([]byte(escaped), nil)
	require.Nil(t, failure)
	require.NotNil(t, ref)
	require.NotContains(t, string(clean), "secret123")
	for _, b := range []string{requestBody, `{"input":"video_url and video_read"}`, `{"input":"hello"}`} {
		clean, ref, failure = d.Prepare([]byte(b), nil)
		require.Nil(t, ref)
		require.Nil(t, failure)
		require.Equal(t, b, string(clean))
	}
}

type fakePeer struct {
	net.Conn
	addr net.Addr
}

func (c fakePeer) RemoteAddr() net.Addr { return c.addr }
func TestVideoURLDialPinsAddress(t *testing.T) {
	ips := []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("10.0.0.1")}
	called := false
	d := videoDialer{
		lookup: func(context.Context, string, string) ([]netip.Addr, error) { return ips, nil },
		dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			called = true
			require.Equal(t, "8.8.8.8:443", addr)
			a, b := net.Pipe()
			t.Cleanup(func() { _ = b.Close() })
			return fakePeer{a, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 443}}, nil
		},
	}
	_, err := d.connect(t.Context(), "tcp", "cdn.example.org:443")
	require.ErrorIs(t, err, errBlockedAddress)
	require.False(t, called)
	ips = ips[:1]
	_, err = d.connect(t.Context(), "tcp", "cdn.example.org:443")
	require.True(t, called)
	require.ErrorIs(t, err, errBlockedAddress)
}

func videoResponse(r io.Reader) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(r), ContentLength: -1}
}

func TestVideoURLDownloadLifetime(t *testing.T) {
	dir := t.TempDir()
	d := NewDownloader([]string{"cdn.example.org"}, nil, dir)
	ref := testInput(t, d)
	data := mp4Fixtures(t)["nonfaststart"]
	var gets int
	d.httpClient.Transport = cdnTransport(func(r *http.Request) (*http.Response, error) {
		gets++
		require.Empty(t, r.Header.Get("Referer"))
		require.Empty(t, r.Header.Get("Authorization"))
		if gets == 1 {
			res := videoResponse(strings.NewReader(""))
			res.StatusCode = 302
			res.Header.Set("Location", "https://cdn.example.org/next")
			return res, nil
		}
		return videoResponse(bytes.NewReader(data)), nil
	})
	s, done, failure := d.Download(t.Context(), 2, ref)
	require.Nil(t, failure)
	require.Equal(t, 2, gets)
	require.Zero(t, d.total.active)
	require.Positive(t, d.total.bytes)
	f, ok := s.reader.(*os.File)
	require.True(t, ok)
	info, err := f.Stat()
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	for range 2 {
		payload, readErr := io.ReadAll(s.Open())
		require.NoError(t, readErr)
		require.Equal(t, data, payload)
	}
	done()
	done()
	_, err = f.Stat()
	require.Error(t, err)
	require.Empty(t, d.users)
	require.Zero(t, d.total)
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, files)
}

type zeroStream struct{}

func (zeroStream) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestVideoURLDownloadFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		want *DownloadError
	}{
		{"redirect", invalidURL}, {"insecure redirect", invalidURL}, {"loop", invalidURL},
		{"large", tooLarge}, {"chunked", tooLarge}, {"bad mp4", invalidMP4}, {"timeout", downloadTimeout},
		{"failure", downloadFailed}, {"status", downloadFailed}, {"cancel", downloadFailed}, {"disk", storageError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			d := NewDownloader([]string{"*"}, nil, dir)
			if tc.name == "disk" {
				d.dir = dir + "/missing"
			}
			input := testInput(t, d)
			calls := 0
			d.httpClient.Transport = cdnTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				resp := videoResponse(bytes.NewReader(mp4Fixtures(t)["audio"]))
				switch tc.name {
				case "redirect", "insecure redirect", "loop":
					resp.StatusCode = 302
					resp.Header.Set("Location", map[string]string{"redirect": "https://127.0.0.1/", "insecure redirect": "http://cdn.example.org/", "loop": videoLink}[tc.name])
				case "large":
					resp.ContentLength = DefaultMaxFileBytes + 1
				case "chunked":
					resp = videoResponse(zeroStream{})
				case "timeout":
					return nil, context.DeadlineExceeded
				case "failure":
					return nil, errors.New(videoLink)
				case "cancel":
					return nil, context.Canceled
				case "status":
					resp.StatusCode = 404
				}
				return resp, nil
			})
			_, _, failure := d.Download(t.Context(), 5, input)
			require.Equal(t, tc.want, failure)
			if tc.name == "loop" {
				require.Equal(t, 4, calls)
			} else {
				require.LessOrEqual(t, calls, 1)
			}
			require.Empty(t, d.users)
			require.Zero(t, d.total)
			files, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, files)
		})
	}
}

func TestVideoURLConcurrency(t *testing.T) {
	d := NewDownloader([]string{"*"}, nil, t.TempDir())
	require.Nil(t, d.reserve(1))
	require.Nil(t, d.reserve(1))
	require.Equal(t, userQuota, d.reserve(1))
	var wg sync.WaitGroup
	for id := int64(2); id <= 7; id++ {
		wg.Go(func() {
			if d.reserve(id) != nil {
				t.Error("unexpected quota failure")
			}
		})
	}
	wg.Wait()
	require.Equal(t, globalQuota, d.reserve(8))
	require.Equal(t, int64(256<<20), d.total.bytes)
	// Finished downloads still own storage until inference is done.
	d.release(1, 2, 0)
	require.Equal(t, userQuota, d.reserve(1))
	require.Equal(t, globalQuota, d.reserve(8))
	d.release(1, 0, 2*DefaultMaxFileBytes)
	for id := int64(2); id <= 7; id++ {
		d.release(id, 1, DefaultMaxFileBytes)
	}
	require.Zero(t, d.total)
	require.Empty(t, d.users)
}

// Exercise the exact boundary with a generated mdat, without allocating an
// MP4-sized byte slice. A second Open must begin at zero on the same file.
func TestVideoURLMaximumFileAndReplay(t *testing.T) {
	data := mp4Fixtures(t)["faststart"]
	pos := bytes.Index(data, []byte("mdat")) - 4
	require.Positive(t, pos)
	binary.BigEndian.PutUint32(data[pos:pos+4], uint32(DefaultMaxFileBytes-int64(pos)))
	d := NewDownloader([]string{"cdn.example.org"}, nil, t.TempDir())
	d.httpClient.Transport = cdnTransport(func(*http.Request) (*http.Response, error) {
		stream := io.MultiReader(bytes.NewReader(data), zeroStream{})
		return videoResponse(io.LimitReader(stream, DefaultMaxFileBytes)), nil
	})
	s, closeFile, failure := d.Download(t.Context(), 1, testInput(t, d))
	require.Nil(t, failure)
	defer closeFile()
	require.Equal(t, DefaultMaxFileBytes, s.Size)
	for range 2 {
		r := s.Open()
		head := make([]byte, len(data))
		_, err := io.ReadFull(r, head)
		require.NoError(t, err)
		require.Equal(t, data, head)
		size, err := io.Copy(io.Discard, r)
		require.NoError(t, err)
		require.Equal(t, DefaultMaxFileBytes, size+int64(len(head)))
	}
}
