package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	titlesMount  = "./media/titles:/srv/vod/media/titles"
	storageMount = "./storage:/srv/vod/storage"
	encodedMount = "./storage/encoded:/srv/vod/storage/encoded:ro"
)

// writableMounts are the only host paths a service may mount without :ro, all in vod (serve);
// the encoder may write storage only.
var writableMounts = []string{titlesMount, storageMount}

func composeVolumes(t *testing.T) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/docker/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]struct {
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for name, s := range doc.Services {
		out[name] = s.Volumes
	}
	return out
}

// The admin panel writes uploaded images; only serve may write, and only to media/titles.
func TestDeploy_OnlyServeWritesMediaTitles(t *testing.T) {
	vols := composeVolumes(t)
	if !slices.Contains(vols["vod"], titlesMount) {
		t.Errorf("vod service lacks the rw mount %q: %v", titlesMount, vols["vod"])
	}
	for name, vs := range vols {
		for _, v := range vs {
			allowed := name == "vod" && slices.Contains(writableMounts, v) || name == "encoder" && v == storageMount
			if strings.HasPrefix(v, "./") && !strings.HasSuffix(v, ":ro") && !allowed {
				t.Errorf("service %s mounts %q writable", name, v)
			}
		}
	}
	for _, need := range []string{"./themes:/srv/vod/theme:ro", "./media:/srv/vod/media:ro", "./seed:/srv/vod/seed:ro"} {
		if !slices.Contains(vols["vod"], need) {
			t.Errorf("vod service lost %q", need)
		}
	}
}

func TestDeploy_SystemdServeWritesMediaTitles(t *testing.T) {
	// no "-": a missing path would be skipped silently and the whole tree stay read-only;
	// the directory is created (as root, owned by vod) before the service starts
	re := regexp.MustCompile(`(?m)^ReadWritePaths=/srv/vod/media/titles$`)
	b, err := os.ReadFile("../../deploy/systemd/vod.service")
	if err != nil {
		t.Fatal(err)
	}
	pre := regexp.MustCompile(`(?m)^ExecStartPre=\+/usr/bin/install -d -o vod -g vod -m 0755 /srv/vod/media/titles$`).FindIndex(b)
	migrate := regexp.MustCompile(`(?m)^ExecStartPre=/usr/local/bin/vod migrate$`).FindIndex(b)
	if pre == nil || migrate == nil || pre[0] > migrate[0] {
		t.Errorf("vod.service must create media/titles in the first ExecStartPre (+install -d -o vod ...)")
	}
	for file, want := range map[string]bool{"../../deploy/systemd/vod.service": true, "../../deploy/systemd/vod-worker.service": false,
		"../../deploy/systemd/vod-encoder.service": false} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := re.Match(b); got != want {
			t.Errorf("%s: ReadWritePaths for media/titles = %v, want %v", file, got, want)
		}
	}
}

func TestDeploy_NginxUploadLimit(t *testing.T) {
	b, err := os.ReadFile("../../deploy/nginx/vod.conf")
	if err != nil {
		t.Fatal(err)
	}
	conf := string(b)
	if !regexp.MustCompile(`(?m)^    client_max_body_size 1m;$`).MatchString(conf) {
		t.Error("server-wide body limit must stay 1m")
	}
	loc := regexp.MustCompile(`location ~ "\^/admin/titles/\[\^/\]\+/images\$" \{([^}]*)\}`).FindStringSubmatch(conf)
	// well above the app's 10 MB: a bigger photo must reach the app, which answers with
	// its message by the image form, not nginx's bare 413 page
	if loc == nil || !strings.Contains(loc[1], "client_max_body_size 64m;") || !strings.Contains(loc[1], "include /etc/nginx/vod-proxy.inc;") {
		t.Fatalf("no 64m upload location for /admin/titles/<id>/images: %v", loc)
	}
}

// Recordings uploaded in the panel: only serve writes them, outside ./media (which nginx serves).
// Recordings are written by serve (uploads) and the encoder (encodings); no other service mounts them.
func TestDeploy_OnlyServeAndEncoderWriteStorage(t *testing.T) {
	vols := composeVolumes(t)
	for _, svc := range []string{"vod", "encoder"} {
		if !slices.Contains(vols[svc], storageMount) {
			t.Errorf("%s service lacks the rw mount %q: %v", svc, storageMount, vols[svc])
		}
	}
	for name, vs := range vols {
		for _, v := range vs {
			if name == "nginx" && v == encodedMount {
				continue // nginx serves the encoded streams, read-only
			}
			if name != "vod" && name != "encoder" && strings.HasPrefix(v, "./storage") {
				t.Errorf("service %s mounts the recordings storage: %q", name, v)
			}
		}
	}
	raw, err := os.ReadFile("../../deploy/docker/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s+VOD_STORAGE_DIR: /srv/vod/storage$`).Match(raw) {
		t.Error("compose does not set VOD_STORAGE_DIR=/srv/vod/storage")
	}
}

func TestDeploy_SystemdServeWritesStorage(t *testing.T) {
	re := regexp.MustCompile(`(?m)^ReadWritePaths=/srv/vod/storage$`)
	b, err := os.ReadFile("../../deploy/systemd/vod.service")
	if err != nil {
		t.Fatal(err)
	}
	pre := regexp.MustCompile(`(?m)^ExecStartPre=\+/usr/bin/install -d -o vod -g vod -m 0750 /srv/vod/storage$`).FindIndex(b)
	migrate := regexp.MustCompile(`(?m)^ExecStartPre=/usr/local/bin/vod migrate$`).FindIndex(b)
	if pre == nil || migrate == nil || pre[0] > migrate[0] {
		t.Errorf("vod.service must create /srv/vod/storage (+install -d -o vod -m 0750) before migrate")
	}
	for file, want := range map[string]bool{"../../deploy/systemd/vod.service": true, "../../deploy/systemd/vod-worker.service": false,
		"../../deploy/systemd/vod-encoder.service": true} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := re.Match(b); got != want {
			t.Errorf("%s: ReadWritePaths for storage = %v, want %v", file, got, want)
		}
	}
}

func TestDeploy_NginxUploadsLocation(t *testing.T) {
	b, err := os.ReadFile("../../deploy/nginx/vod.conf")
	if err != nil {
		t.Fatal(err)
	}
	loc := regexp.MustCompile(`location \^~ /admin/uploads/ \{([^}]*)\}`).FindStringSubmatch(string(b))
	if loc == nil {
		t.Fatal("no `location ^~ /admin/uploads/` block")
	}
	for _, want := range []string{"client_max_body_size 40m;", "proxy_request_buffering off;", "proxy_read_timeout 300s;", "include /etc/nginx/vod-proxy.inc;"} {
		if !strings.Contains(loc[1], want) {
			t.Errorf("uploads location lacks %q", want)
		}
	}
}

// The encoder runs ffmpeg at the lowest priority under systemd as well, and
// is given time to stop ffmpeg (10 s) and put its job back in the queue (10 s).
func TestDeploy_EncoderService(t *testing.T) {
	b, err := os.ReadFile("../../deploy/systemd/vod-encoder.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"ExecStart=/usr/local/bin/vod encoder", "Nice=19", "IOSchedulingClass=idle", "TimeoutStopSec=30",
		// nice works inside one cgroup only: the unit's weight is what yields to vod
		"CPUWeight=1", "IOWeight=1"} {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(line) + `$`).Match(b) {
			t.Errorf("vod-encoder.service lacks %q", line)
		}
	}
	raw, err := os.ReadFile("../../deploy/docker/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]struct {
			Command []string `yaml:"command"`
			Build   struct {
				Target string `yaml:"target"`
			} `yaml:"build"`
			StopGrace string `yaml:"stop_grace_period"`
			CPUShares int    `yaml:"cpu_shares"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	// the encoder image carries the pinned Shaka Packager
	df, err := os.ReadFile("../../deploy/docker/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	stage := string(df)[strings.Index(string(df), "AS encoder"):]
	stage = stage[:strings.Index(stage, "\nFROM ")]
	if !regexp.MustCompile(`ADD --checksum=sha256:[0-9a-f]{64} https://github\.com/shaka-project/shaka-packager/releases/download/v3\.9\.3/packager-linux-x64 /usr/local/bin/packager`).MatchString(stage) {
		t.Errorf("encoder stage lacks the pinned packager:\n%s", stage)
	}
	enc, ok := doc.Services["encoder"]
	if !ok || !slices.Equal(enc.Command, []string{"encoder"}) || enc.Build.Target != "encoder" || enc.StopGrace != "30s" || enc.CPUShares != 2 {
		t.Errorf("compose encoder = %+v, want command [encoder], build target encoder, stop_grace_period 30s, cpu_shares 2", enc)
	}
}

// Streams: vod signs links and nginx checks them with the same secret, which must be set;
// files the app and encoder write are readable by nginx's group; nginx reads encoded/ only.
func TestDeploy_StreamSecretAndPermissions(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/docker/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]struct {
			User        string            `yaml:"user"`
			Environment map[string]string `yaml:"environment"`
			Volumes     []string          `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	secret := regexp.MustCompile(`^\$\{VOD_STREAM_SECRET:\?.+\}$`)
	for _, svc := range []string{"vod", "nginx"} {
		if !secret.MatchString(doc.Services[svc].Environment["VOD_STREAM_SECRET"]) {
			t.Errorf("%s: VOD_STREAM_SECRET = %q, want ${VOD_STREAM_SECRET:?...}", svc, doc.Services[svc].Environment["VOD_STREAM_SECRET"])
		}
	}
	if got := doc.Services["vod"].Environment["VOD_NGINX_URL"]; got != "http://nginx" {
		t.Errorf("vod: VOD_NGINX_URL = %q", got)
	}
	for _, svc := range []string{"vod", "encoder"} {
		if got := doc.Services[svc].User; got != "65532:${VOD_NGINX_GID:-101}" {
			t.Errorf("%s: user = %q", svc, got)
		}
	}
	ng := doc.Services["nginx"].Volumes
	for _, v := range []string{encodedMount, "../nginx/vod-stream.inc:/etc/nginx/vod-stream.inc:ro", "../nginx/templates:/etc/nginx/templates:ro"} {
		if !slices.Contains(ng, v) {
			t.Errorf("nginx lacks volume %q: %v", v, ng)
		}
	}
	tpl, err := os.ReadFile("../../deploy/nginx/templates/vod-stream-secret.inc.template")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(tpl)) != `set $vod_stream_secret "${VOD_STREAM_SECRET}";` {
		t.Errorf("template = %q", tpl)
	}
}

// nginx mounts storage/encoded: if Docker created it (root's) before serve did,
// serve could not write the check file and would restart in a loop. The install
// step creates it with storage, owned by the app with nginx's group.
func TestDeploy_ReadmeCreatesEncodedDir(t *testing.T) {
	b, err := os.ReadFile("../../deploy/README.md")
	if err != nil {
		t.Fatal(err)
	}
	compose, err := os.ReadFile("../../deploy/docker/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string][]byte{"deploy/README.md": b, "docker-compose.yml": compose} {
		if !strings.Contains(string(doc), "mkdir -p media/titles storage/encoded && sudo chown -R 65532:101 media/titles storage") &&
			!strings.Contains(string(doc), "mkdir -p storage/encoded && sudo chown -R 65532:101 storage") {
			t.Errorf("%s: the install step must create storage/encoded before the first start", name)
		}
	}
}
