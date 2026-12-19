package minilm

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type installTestServer struct {
	URL     string
	count   atomic.Int32
	handler http.Handler
}

func newInstallServer(t *testing.T, _ bool) *installTestServer {
	t.Helper()
	server := &installTestServer{URL: "https://fixture.invalid"}
	model, tokenizer := []byte("fixture onnx"), []byte("fixture tokenizer")
	mux := http.NewServeMux()
	mux.HandleFunc("/onnx/model.onnx", func(w http.ResponseWriter, _ *http.Request) {
		server.count.Add(1)
		_, _ = w.Write(model)
	})
	mux.HandleFunc("/tokenizer.json", func(w http.ResponseWriter, _ *http.Request) {
		server.count.Add(1)
		_, _ = w.Write(tokenizer)
	})
	server.handler = mux
	return server
}

func (s *installTestServer) Client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		s.handler.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}
}

func (s *installTestServer) requests() int { return int(s.count.Load()) }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func fakePython(t *testing.T, inference string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "python3.13")
	script := fmt.Sprintf(`#!/bin/sh
[ "$1" = "-I" ] && shift
if [ "$1" = "-m" ] && [ "$2" = "venv" ]; then
  /bin/mkdir -p "$3/bin"
  /bin/cat > "$3/bin/python" <<'PY'
#!/bin/sh
if [ "$1" = "-I" ] && [ "$2" = "-m" ] && [ "$3" = "pip" ]; then exit 0; fi
if [ "$1" = "-I" ] && [ "$2" = "-B" ]; then printf '%%s' '%s'; exit 0; fi
exit 7
PY
  /bin/chmod 700 "$3/bin/python"
  exit 0
fi
exit 8
`, strings.ReplaceAll(inference, "'", "'\\''"))
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

var _ io.Reader = strings.NewReader("")
