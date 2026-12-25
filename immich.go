package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Immich is the optional link to a family photo server. Photos are sent one at
// a time in the background, and its picture search and people's names come back.
// Nothing here ever deletes or changes anything already on the server.
type Immich struct {
	store *Store
	lib   *Library
	wake  chan struct{}
	http  *http.Client

	mu      sync.Mutex
	cfg     immichConfig
	version [2]int
	trouble string // shown in Settings; empty when all is well
	stopped bool   // the key was refused, so wait until it's changed
	setups  int    // goes up whenever the settings change

	queue    [][2]int64 // photo and copy to send next; only Run touches these
	queuedAt time.Time
	queueKey string

	left leftToSend
}

// leftToSend is what Settings says about progress. Working it out goes through
// every photo, so it's done now and then and adjusted in between.
type leftToSend struct {
	sync.Mutex
	key                         string
	at                          time.Time
	took                        time.Duration
	sent, ready, waiting, stuck int
	waitingOn                   []string
}

type immichConfig struct {
	URL, Key string
	Send     bool // send photos, not just search
	KBps     int  // upload speed limit; 0 means none
}

func (c immichConfig) On() bool { return c.URL != "" && c.Key != "" }

// Permissions to tick when making the key in Immich.
var immichPermissions = []string{"asset.read", "asset.upload", "asset.view", "asset.download", "person.read"}

func NewImmich(store *Store, lib *Library) *Immich {
	im := &Immich{store: store, lib: lib, wake: make(chan struct{}, 1), http: &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 2 * time.Minute,
		},
		// Following a redirect could hand the key to another site.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Host != via[0].URL.Host || via[0].URL.Scheme == "https" && req.URL.Scheme != "https" || len(via) > 3 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}}
	im.load()
	return im
}

func (im *Immich) load() {
	c := immichConfig{URL: im.store.Setting("immich_url", ""), Send: im.store.Setting("immich_send", "1") == "1", KBps: 300}
	fmt.Sscan(im.store.Setting("immich_kbps", "300"), &c.KBps)
	if raw, err := base64.StdEncoding.DecodeString(im.store.Setting("immich_key", "")); err == nil && len(raw) > 0 {
		if key, err := unprotect(raw); err == nil {
			c.Key = string(key)
		} else {
			log.Printf("immich key: %v", err)
		}
	}
	im.mu.Lock()
	im.cfg, im.stopped, im.trouble, im.version = c, false, "", [2]int{}
	im.setups++
	im.mu.Unlock()
	im.nudge()
}

func (im *Immich) nudge() {
	select {
	case im.wake <- struct{}{}:
	default:
	}
}

func (im *Immich) Config() immichConfig {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.cfg
}

func (im *Immich) say(trouble string) {
	im.mu.Lock()
	im.trouble = trouble
	im.mu.Unlock()
}

// Save checks the address and key work before keeping them.
func (im *Immich) Save(ctx context.Context, c immichConfig) error {
	address, err := tidyURL(c.URL)
	if err != nil {
		return err
	}
	old := im.Config()
	if c.Key == "" && address == old.URL {
		c.Key = old.Key // left blank: keep the one we have, but only for the same server
	}
	if c.Key == "" {
		return sayable("Please paste in an API key.")
	}
	c.URL = address
	if err := im.check(ctx, c); err != nil {
		return err
	}
	sealed, err := protect([]byte(c.Key))
	if err != nil {
		return err
	}
	send := "0"
	if c.Send {
		send = "1"
	}
	for k, v := range map[string]string{"immich_url": c.URL, "immich_key": base64.StdEncoding.EncodeToString(sealed), "immich_send": send, "immich_kbps": fmt.Sprint(c.KBps)} {
		if err := im.store.SetSetting(k, v); err != nil {
			return err
		}
	}
	if old.URL != c.URL {
		// A different server: what we know about the last one doesn't apply.
		if _, err := im.store.db.Exec("UPDATE photos SET immich_id='', send_tries=0, send_error=''"); err != nil {
			return err
		}
	} else if _, err := im.store.db.Exec("UPDATE photos SET send_tries=0, send_error='' WHERE immich_id='' AND send_tries>0"); err != nil {
		return err
	}
	im.load()
	return nil
}

func (im *Immich) Forget() error {
	if _, err := im.store.db.Exec("DELETE FROM settings WHERE key IN ('immich_url','immich_key')"); err != nil {
		return err
	}
	im.load()
	return nil
}

// tidyURL accepts what people paste: with or without https://, /api or /photos.
func tidyURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", sayable("Please fill in the Immich address.")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return "", sayable("That address doesn’t look right. It should look like https://photos.example.com")
	}
	if u.Scheme == "http" && !homeHost(u.Hostname()) {
		return "", sayable("That address isn’t secure, so photos and the key could be read along the way. Use one starting with https://")
	}
	return u.Scheme + "://" + u.Host, nil
}

// homeHost is true for addresses that stay on the home network or a VPN,
// where plain http is acceptable.
func homeHost(h string) bool {
	if ip := net.ParseIP(h); ip != nil {
		_, tailscale, _ := net.ParseCIDR("100.64.0.0/10")
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || tailscale.Contains(ip)
	}
	return !strings.Contains(h, ".") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".lan") || strings.HasSuffix(h, ".home.arpa")
}

type statusError struct {
	code int
	body string
}

func (e statusError) Error() string { return fmt.Sprintf("immich said %d: %s", e.code, e.body) }

func isStatus(err error, codes ...int) bool {
	var s statusError
	if errors.As(err, &s) {
		for _, c := range codes {
			if s.code == c {
				return true
			}
		}
	}
	return false
}

func (im *Immich) request(ctx context.Context, c immichConfig, method, path string, body any, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+"/api"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return im.do(req, c, out)
}

func (im *Immich) do(req *http.Request, c immichConfig, out any) error {
	req.Header.Set("x-api-key", c.Key)
	req.Header.Set("Accept", "application/json")
	res, err := im.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return statusError{res.StatusCode, string(b)}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(out)
}

func (im *Immich) check(ctx context.Context, c immichConfig) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var pong struct{ Res string }
	if err := im.request(ctx, c, "GET", "/server/ping", nil, &pong); err != nil || pong.Res != "pong" {
		log.Printf("immich ping: %v", err)
		return sayable("I couldn’t reach Immich at " + c.URL + ". Check the address, and that the server is on.")
	}
	var key struct{ Permissions []string }
	if err := im.request(ctx, c, "GET", "/api-keys/me", nil, &key); err != nil {
		log.Printf("immich key check: %v", err)
		if isStatus(err, 401, 403) {
			return sayable("Immich didn’t accept that API key. Copy it again, or make a new one.")
		}
		return sayable("I reached Immich, but couldn’t check the API key. Please try again.")
	}
	has := map[string]bool{}
	for _, p := range key.Permissions {
		has[p] = true
	}
	var missing []string
	for _, p := range immichPermissions {
		if !has["all"] && !has[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return sayable("That API key works, but it also needs these permissions: " + strings.Join(missing, ", ") + ".")
	}
	return nil
}

// newer reports whether the server is at least the given version.
func (im *Immich) newer(ctx context.Context, c immichConfig, major, minor int) bool {
	im.mu.Lock()
	v := im.version
	im.mu.Unlock()
	if v[0] == 0 {
		var got struct{ Major, Minor int }
		if im.request(ctx, c, "GET", "/server/version", nil, &got) != nil {
			return false
		}
		v = [2]int{got.Major, got.Minor}
		im.mu.Lock()
		im.version = v
		im.mu.Unlock()
	}
	return v[0] > major || v[0] == major && v[1] >= minor
}

// Run sends photos and refreshes names until the app closes.
func (im *Immich) Run(ctx context.Context) {
	wait := func(d time.Duration) {
		select {
		case <-ctx.Done():
		case <-im.wake:
		case <-time.After(d):
		}
	}
	pause := time.Minute
	var lastPeople time.Time
	for ctx.Err() == nil {
		im.mu.Lock()
		c, stopped := im.cfg, im.stopped
		im.mu.Unlock()
		if !c.On() || stopped {
			wait(time.Hour)
			lastPeople = time.Time{}
			continue
		}
		if time.Since(lastPeople) > 30*time.Minute {
			if err := im.syncPeople(ctx, c); err != nil {
				log.Printf("immich names: %v", err)
				if im.failed(err) {
					continue
				}
				// Names are a nicety: if only they fail, photos can still go.
				if answered := (statusError{}); !errors.As(err, &answered) {
					wait(pause)
					pause = min(pause*2, 30*time.Minute)
					continue
				}
			}
			lastPeople = time.Now()
		}
		// This carries on while sticks are being read: the first read of a big
		// collection takes hours, and sending is slow enough not to get in its way.
		if !c.Send {
			wait(10 * time.Second)
			continue
		}
		sent, err := im.sendNext(ctx, c)
		switch {
		case err != nil:
			log.Printf("immich send: %v", err)
			if !im.failed(err) {
				wait(pause)
				pause = min(pause*2, 30*time.Minute)
			}
		case sent:
			im.say("")
			pause = time.Minute
			wait(time.Second)
		default:
			im.say("")
			wait(10 * time.Second)
		}
	}
}

// failed records why, and reports whether to stop trying until Settings change.
func (im *Immich) failed(err error) bool {
	im.mu.Lock()
	defer im.mu.Unlock()
	if isStatus(err, 401, 403) {
		im.stopped = true
		im.trouble = "Immich is refusing the API key. It may have been deleted. Put a new one in below."
		return true
	}
	im.trouble = "I can’t reach Immich just now. I’ll keep trying."
	if answered := (statusError{}); errors.As(err, &answered) {
		im.trouble = fmt.Sprintf("Immich had a problem (error %d). I’ll keep trying.", answered.code)
	}
	return false
}

const maxTries = 3

// situation changes when different photos can be sent: sticks come and go, and
// the settings change.
func (im *Immich) situation() string {
	online := im.lib.Online()
	slices.Sort(online)
	im.mu.Lock()
	defer im.mu.Unlock()
	return fmt.Sprint(im.setups, online, " ")
}

// sendNext uploads one photo that can be read right now. Sticks go first, since
// they may be unplugged, and videos go last, since they're big.
func (im *Immich) sendNext(ctx context.Context, c immichConfig) (bool, error) {
	online, key := im.lib.Online(), im.situation()
	if len(im.queue) == 0 {
		// If there was nothing to do, there still isn't until something changes.
		key += fmt.Sprint(im.store.version.Load(), im.store.added.Load())
	}
	if im.queueKey != key || time.Since(im.queuedAt) > 10*time.Minute {
		// Finding what's next means looking through everything, so take a batch.
		rows, err := im.store.db.Query(`SELECT p.id, c.id FROM copies c JOIN photos p ON p.id=c.photo_id
			WHERE p.immich_id='' AND p.send_tries<? AND c.source_id IN (`+joinIDs(online)+`)
			ORDER BY p.send_tries, p.kind='video', c.source_id=?, p.taken DESC LIMIT 200`, maxTries, im.lib.pcID)
		if err != nil {
			return false, err
		}
		im.queue, im.queueKey, im.queuedAt = nil, key, time.Now()
		for rows.Next() {
			var next [2]int64
			if err := rows.Scan(&next[0], &next[1]); err != nil {
				rows.Close()
				return false, err
			}
			im.queue = append(im.queue, next)
		}
		if err := rows.Close(); err != nil {
			return false, err
		}
		if len(im.queue) > 0 {
			im.queueKey = im.situation()
		}
	}
	if len(im.queue) == 0 {
		return false, nil
	}
	id, copyID := im.queue[0][0], im.queue[0][1]
	if im.queue = im.queue[1:]; len(im.queue) == 0 {
		im.queueKey = "" // see if there's more
	}
	copies, err := im.store.copyRows("id=?", copyID)
	if err != nil {
		return false, err
	}
	p, err := im.store.Photo(id)
	if err != nil {
		return false, err
	}
	if len(copies) == 0 || p.ImmichID != "" {
		return true, nil // moved since, or a second copy of one just sent
	}
	path := im.lib.FullPath(copies[0])
	asset, err := im.upload(ctx, c, path, p)
	if err == nil {
		_, err = im.store.db.Exec("UPDATE photos SET immich_id=?, send_error='' WHERE id=?", asset, id)
		return true, err
	}
	var local localError
	switch {
	case errors.As(err, &local):
		im.skip(id, maxTries-1, err) // moved or unreadable; one more go later
	case isStatus(err, 413):
		im.skip(id, maxTries, errors.New("too big for the server"))
	case isStatus(err, 400, 415, 422):
		im.skip(id, 1, err)
	case errors.Is(err, errInBin):
		im.skip(id, maxTries, err)
	case isStatus(err, 500):
		im.skip(id, 1, err) // could be this file; try others, and stop after 3
		return false, err
	default:
		return false, err
	}
	return true, nil
}

func (im *Immich) skip(id int64, tries int, why error) {
	log.Printf("immich photo %d: %v", id, why)
	im.store.db.Exec("UPDATE photos SET send_tries=send_tries+?, send_error=? WHERE id=?", tries, why.Error(), id)
}

type localError struct{ error }

var errInBin = errors.New("someone put this in Immich’s bin, so it stays there")

func (im *Immich) upload(ctx context.Context, c immichConfig, path string, p Photo) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", localError{err}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", localError{err}
	}
	h := sha1.New() // what Immich itself uses to spot duplicates
	if _, err := io.Copy(h, f); err != nil {
		return "", localError{err}
	}
	sum := base64.StdEncoding.EncodeToString(h.Sum(nil))

	// Ask first, so a photo already on the server is never sent again.
	var check struct {
		Results []struct {
			Action, Reason, AssetID string
			IsTrashed               bool
		}
	}
	if err := im.request(ctx, c, "POST", "/assets/bulk-upload-check", map[string]any{"assets": []map[string]string{{"id": "1", "checksum": sum}}}, &check); err != nil {
		return "", err
	}
	if len(check.Results) == 1 && check.Results[0].Action == "reject" {
		r := check.Results[0]
		if r.IsTrashed {
			return "", errInBin
		}
		if r.AssetID != "" {
			return r.AssetID, nil
		}
		return "", statusError{415, r.Reason}
	}

	taken, err := time.ParseInLocation("2006-01-02T15:04:05", p.Taken, time.Local)
	if err != nil {
		taken = info.ModTime()
	}
	name := filepath.Base(path)
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	var head bytes.Buffer
	form := multipart.NewWriter(&head)
	for _, kv := range [][2]string{
		{"fileCreatedAt", stamp(taken)}, {"fileModifiedAt", stamp(info.ModTime())}, {"filename", name},
		{"deviceAssetId", p.Hash}, {"deviceId", "grandmas-photos"}, // required before Immich v3
	} {
		form.WriteField(kv[0], kv[1])
	}
	if _, err := form.CreateFormFile("assetData", name); err != nil {
		return "", err
	}
	open := head.Len()
	form.Close()
	tail := append([]byte(nil), head.Bytes()[open:]...)
	head.Truncate(open)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", localError{err}
	}
	body := &slowReader{ctx: ctx, r: io.MultiReader(&head, f, bytes.NewReader(tail)), perSecond: c.KBps * 1024}
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL+"/api/assets", body)
	if err != nil {
		return "", err
	}
	// A known length keeps reverse proxies happy.
	req.ContentLength = int64(open) + info.Size() + int64(len(tail))
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("x-immich-checksum", sum)
	var got struct{ ID, Status string }
	if err := im.do(req, c, &got); err != nil {
		if _, gone := os.Stat(path); gone != nil {
			return "", localError{gone} // the stick was pulled out mid-way
		}
		return "", err
	}
	if got.ID == "" {
		return "", errors.New("immich accepted the photo but gave no id")
	}
	return got.ID, nil
}

// slowReader leaves room on the line for everything else in the house.
type slowReader struct {
	ctx       context.Context
	r         io.Reader
	perSecond int
}

func (s *slowReader) Read(p []byte) (int, error) {
	if s.perSecond > 0 {
		p = p[:min(len(p), max(1024, s.perSecond/10))]
	}
	n, err := s.r.Read(p)
	if s.perSecond > 0 && n > 0 {
		select {
		case <-s.ctx.Done():
			return n, s.ctx.Err()
		case <-time.After(time.Duration(n) * time.Second / time.Duration(s.perSecond)):
		}
	}
	return n, err
}

// ---- finding ----

type assetPage struct {
	Assets struct {
		Items      []struct{ ID string }
		NextPage   *string
		NextCursor *string
	}
}

// Smart asks Immich what a photo looks like: "dog on a beach". It always
// returns its nearest guesses, best first, so callers must present it as such.
func (im *Immich) Smart(ctx context.Context, words string, size int) ([]string, error) {
	c := im.Config()
	if !c.On() || strings.TrimSpace(words) == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var page assetPage
	if err := im.request(ctx, c, "POST", "/search/smart", map[string]any{"query": words, "size": size}, &page); err != nil {
		return nil, err
	}
	var ids []string
	for _, a := range page.Assets.Items {
		ids = append(ids, a.ID)
	}
	return ids, nil
}

// syncPeople copies the names given to faces in Immich, so that searching for
// a person works here instantly and without the internet.
func (im *Immich) syncPeople(ctx context.Context, c immichConfig) error {
	type person struct {
		ID       string
		Name     string
		IsHidden bool
	}
	var people []person
	for page := 1; page < 100; page++ {
		var got struct {
			People      []person
			HasNextPage bool
		}
		if err := im.request(ctx, c, "GET", fmt.Sprintf("/people?size=500&page=%d", page), nil, &got); err != nil {
			return err
		}
		people = append(people, got.People...)
		if !got.HasNextPage {
			break
		}
	}
	modern := im.newer(ctx, c, 3, 2) // 'filter' and 'cursor' replaced the old fields
	names := map[string][]string{}   // immich asset -> names
	for _, who := range people {
		if strings.TrimSpace(who.Name) == "" || who.IsHidden {
			continue
		}
		body := map[string]any{"size": 1000}
		if modern {
			body["filter"] = map[string]any{"personIds": map[string]any{"any": []string{who.ID}}}
		} else {
			body["personIds"] = []string{who.ID}
		}
		for range 100 {
			var page assetPage
			if err := im.request(ctx, c, "POST", "/search/metadata", body, &page); err != nil {
				return err
			}
			for _, a := range page.Assets.Items {
				names[a.ID] = append(names[a.ID], who.Name)
			}
			if next := page.Assets.NextCursor; modern && next != nil && *next != "" {
				body["cursor"] = *next
			} else if next := page.Assets.NextPage; !modern && next != nil && *next != "" {
				var n int
				fmt.Sscan(*next, &n)
				body["page"] = n
			} else {
				break
			}
		}
	}
	type row struct {
		id             int64
		immich, people string
	}
	var rows []row
	res, err := im.store.db.Query("SELECT id, immich_id, people FROM photos WHERE immich_id<>''")
	if err != nil {
		return err
	}
	for res.Next() {
		var r row
		if err := res.Scan(&r.id, &r.immich, &r.people); err != nil {
			res.Close()
			return err
		}
		rows = append(rows, r)
	}
	if err := res.Close(); err != nil {
		return err
	}
	for _, r := range rows {
		list := names[r.immich]
		sort.Strings(list)
		if want := strings.Join(list, ", "); want != r.people {
			if err := im.store.reword(r.id, func(p *Photo) { p.People = want }); err != nil {
				return err
			}
		}
	}
	return nil
}

// Fetch streams something back from Immich: an original, or a playable video.
func (im *Immich) Fetch(ctx context.Context, assetID, what string, headers http.Header) (*http.Response, error) {
	c := im.Config()
	if !c.On() || assetID == "" {
		return nil, errors.New("not on Immich")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.URL+"/api/assets/"+url.PathEscape(assetID)+"/"+what, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", c.Key)
	for _, h := range []string{"Range", "If-Range"} {
		if v := headers.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	res, err := im.http.Do(req)
	if err == nil && res.StatusCode/100 != 2 && res.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		res.Body.Close()
		return nil, statusError{res.StatusCode, ""}
	}
	return res, err
}

type ImmichStatus struct {
	On                          bool
	Config                      immichConfig
	Trouble                     string
	Sent, Ready, Waiting, Stuck int
	WaitingOn                   []string // sticks to plug in so the rest can go
}

func (im *Immich) Status() ImmichStatus {
	im.mu.Lock()
	st := ImmichStatus{On: im.cfg.On(), Config: im.cfg, Trouble: im.trouble}
	im.mu.Unlock()
	if !st.On {
		return st
	}
	im.store.db.QueryRow("SELECT COUNT(*) FROM photos WHERE immich_id<>''").Scan(&st.Sent)
	l := &im.left
	l.Lock()
	defer l.Unlock()
	if key := im.situation(); l.key != key || time.Since(l.at) > max(10*time.Second, 30*l.took) {
		start := time.Now()
		if err := im.countLeft(l); err != nil {
			log.Printf("immich status: %v", err)
		}
		l.key, l.sent, l.at, l.took = key, st.Sent, time.Now(), time.Since(start)
	}
	st.Ready, st.Waiting, st.Stuck, st.WaitingOn = max(0, l.ready-(st.Sent-l.sent)), l.waiting, l.stuck, l.waitingOn
	return st
}

func (im *Immich) countLeft(l *leftToSend) error {
	l.ready, l.waiting, l.stuck, l.waitingOn = 0, 0, 0, nil
	online := im.lib.Online()
	var last int64
	var here, stuck bool
	var on []int64
	needed := map[int64]bool{}
	done := func() {
		switch {
		case last == 0:
		case stuck:
			l.stuck++
		case here:
			l.ready++
		default:
			l.waiting++
			for _, id := range on {
				needed[id] = true
			}
		}
		here, on = false, on[:0]
	}
	err := im.store.everyCopy("LENGTH(p.immich_id)=0", func(f []string) {
		photo, source := atoi(f[0]), atoi(f[1])
		if photo != last {
			done()
			last = photo
		}
		stuck = atoi(f[2]) >= maxTries
		here = here || slices.Contains(online, source)
		on = append(on, source)
	}, "c.photo_id", "c.source_id", "p.send_tries")
	if err != nil {
		return err
	}
	done()
	sources, err := im.store.Sources()
	for _, s := range sources {
		if needed[s.ID] {
			l.waitingOn = append(l.waitingOn, s.Title())
		}
	}
	return err
}
