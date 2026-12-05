//go:build integration

package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/google/uuid"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// This opt-in test restarts only containers explicitly supplied by the isolated
// release harness. Never set these names to application/developer containers.
func TestNextReleaseProcessAndStorageRestart(t *testing.T) {
	pgName, s3Name := os.Getenv("PULSE_RESTART_TEST_POSTGRES"), os.Getenv("PULSE_RESTART_TEST_MINIO")
	if pgName == "" || s3Name == "" {
		t.Skip("isolated restart containers are not supplied")
	}
	for _, name := range []string{pgName, s3Name} {
		out, e := exec.Command("docker", "inspect", "--format", "{{index .Config.Labels \"pulse.task\"}}", name).Output()
		if e != nil || strings.TrimSpace(string(out)) != "next-release" {
			t.Fatal("restart requires dedicated next-release containers")
		}
	}
	f := newReleaseFixture(t)
	ctx := context.Background()
	a, at := f.person(t, "restart-a@release.test", "female")
	b, bt := f.person(t, "restart-b@release.test", "male")
	match, conv := f.match(t, a, b, at, bt)
	f.request(t, "POST", "/api/v1/conversations/"+conv+"/messages", messageBody("Сохранённая история", uuid.NewString(), nil), at.AccessToken, 201)
	f.request(t, "DELETE", "/api/v1/matches/"+match, "", at.AccessToken, 204)
	f.request(t, "POST", "/api/v1/admin/users/"+a+"/hide", `{"reason":"Сохранить ограничение"}`, f.adminToken, 204)
	f.request(t, "POST", "/api/v1/admin/users/"+b+"/block", `{"reason":"Сохранить блокировку"}`, f.adminToken, 200)
	support := f.request(t, "POST", "/api/v1/support", "", at.AccessToken, 200)
	var sc domain.ConversationView
	json.Unmarshal(support.Body.Bytes(), &sc)
	f.request(t, "POST", "/api/v1/conversations/"+sc.ID+"/messages", messageBody("Сохранённое обращение", uuid.NewString(), nil), at.AccessToken, 201)
	event := uuid.NewString()
	_, e := f.s.pool.Exec(ctx, `INSERT INTO outbox(event_id,user_id,type,resource_id,available_at,lease_until,lease_token) VALUES($1::uuid,$2::uuid,'support.message',$3::uuid,clock_timestamp()+interval '1 day',clock_timestamp()+interval '1 day',gen_random_uuid())`, event, a, sc.ID)
	if e != nil {
		t.Fatal(e)
	}
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../.."))
	binary := filepath.Join(t.TempDir(), "pulse-api")
	build := exec.Command("go", "build", "-o", binary, "./cmd/api")
	build.Dir = root
	if out, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build backend: %v %s", e, out)
	}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	address := listener.Addr().String()
	listener.Close()
	baseURL := "http://" + address
	db := f.s.pool.Config().ConnConfig
	priv, pub, _ := webpush.GenerateVAPIDKeys()
	env := map[string]string{"APP_ENV": "test", "HTTP_ADDR": address, "DB_HOST": db.Host, "DB_PORT": fmt.Sprint(db.Port), "DB_USER": db.User, "DB_PASSWORD": db.Password, "DB_NAME": db.Database, "DB_SSLMODE": "disable", "JWT_SECRET": strings.Repeat("s", 32), "JWT_ISSUER": "pulse-test", "JWT_ACCESS_TTL": "1m", "JWT_REFRESH_TTL": "1h", "S3_ENDPOINT": os.Getenv("S3_ENDPOINT"), "S3_PUBLIC_ENDPOINT": os.Getenv("S3_PUBLIC_ENDPOINT"), "S3_BUCKET": os.Getenv("S3_BUCKET"), "S3_ACCESS_KEY": os.Getenv("S3_ACCESS_KEY"), "S3_SECRET_KEY": os.Getenv("S3_SECRET_KEY"), "VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:test@example.test", "CORS_ALLOWED_ORIGINS": "https://pulse.test"}
	start := func() func() {
		t.Helper()
		cmd := exec.Command(binary)
		cmd.Dir = root
		for _, entry := range os.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			if _, replace := env[key]; !replace {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		for key, value := range env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		var logs bytes.Buffer
		cmd.Stdout = &logs
		cmd.Stderr = &logs
		if e := cmd.Start(); e != nil {
			t.Fatal(e)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		var stopOnce sync.Once
		stop := func() {
			stopOnce.Do(func() {
				_ = cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					_ = cmd.Process.Kill()
					<-done
					t.Error("backend did not stop gracefully")
				}
			})
		}
		t.Cleanup(stop)
		ready := false
		client := http.Client{Timeout: time.Second}
		for i := 0; i < 100; i++ {
			res, e := client.Get(baseURL + "/health/ready")
			if e == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					ready = true
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !ready {
			stop()
			t.Fatal("backend did not become ready")
		}
		return stop
	}
	call := func(method, path, body, token string, status int) []byte {
		t.Helper()
		r, _ := http.NewRequest(method, baseURL+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		res, e := (&http.Client{Timeout: 3 * time.Second}).Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		if res.StatusCode != status {
			t.Fatalf("process %s %s: %d expected %d", method, path, res.StatusCode, status)
		}
		return data
	}
	stop := start()
	history := call("GET", "/api/v1/conversations/"+conv+"/messages", "", at.AccessToken, 200)
	if !bytes.Contains(history, []byte("Сохранённая история")) {
		t.Fatal("process cannot read saved history")
	}
	stop()
	// A real PostgreSQL and MinIO stop/start, retaining only this harness's volumes.
	for _, name := range []string{pgName, s3Name} {
		if e = exec.Command("docker", "restart", name).Run(); e != nil {
			t.Fatal(e)
		}
	}
	for i := 0; i < 100; i++ {
		if f.s.pool.Ping(ctx) == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, e = f.s.pool.Exec(ctx, `UPDATE outbox SET available_at=clock_timestamp(),lease_until=clock_timestamp()-interval '1 second' WHERE event_id=$1::uuid`, event); e != nil {
		t.Fatal(e)
	}
	stop = start()
	defer stop()
	history = call("GET", "/api/v1/conversations/"+conv+"/messages", "", at.AccessToken, 200)
	if !bytes.Contains(history, []byte("Сохранённая история")) {
		t.Fatal("history lost after restart")
	}
	call("POST", "/api/v1/conversations/"+conv+"/messages", messageBody("Закрыто", uuid.NewString(), nil), at.AccessToken, 403)
	call("GET", "/api/v1/feed", "", bt.AccessToken, 403)
	view := call("GET", "/api/v1/profile", "", at.AccessToken, 200)
	if !bytes.Contains(view, []byte(`"admin_hidden":true`)) {
		t.Fatal("hide state lost")
	}
	var pv struct {
		Photos []struct {
			URL string `json:"url"`
		} `json:"photos"`
	}
	json.Unmarshal(view, &pv)
	if len(pv.Photos) != 1 {
		t.Fatal("photo metadata lost")
	}
	response, e := http.Get(pv.Photos[0].URL)
	if e != nil {
		t.Fatal(e)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("S3 object lost")
	}
	supportHistory := call("GET", "/api/v1/conversations/"+sc.ID+"/messages", "", at.AccessToken, 200)
	if !bytes.Contains(supportHistory, []byte("Сохранённое обращение")) {
		t.Fatal("support history lost")
	}
	completed := false
	for i := 0; i < 100; i++ {
		f.s.pool.QueryRow(ctx, `SELECT completed_at IS NOT NULL FROM outbox WHERE event_id=$1::uuid`, event).Scan(&completed)
		if completed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !completed {
		t.Fatal("leased outbox event was not recovered after process restart")
	}
}
