package bridge

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"
)

func TestBridgeClientUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "bridge.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(StatusResponse{
			OK:            true,
			PluginVersion: "0.1.0",
			ActiveAlias:   "pro1",
			PaseoReady:    true,
		})
	})
	mux.HandleFunc("/reload", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ReloadResponse{
			Reloaded:    2,
			SkippedBusy: 1,
		})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	client := NewClient(sock)
	stat, err := client.Status(context.Background())
	if err != nil || !stat.OK || stat.ActiveAlias != "pro1" {
		t.Fatalf("Status: %+v, err=%v", stat, err)
	}
	rel, err := client.Reload(context.Background(), ReloadRequest{Reason: "test"})
	if err != nil || rel.Reloaded != 2 || rel.SkippedBusy != 1 {
		t.Fatalf("Reload: %+v, err=%v", rel, err)
	}
}
