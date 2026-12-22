package worker

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// IdentityProxy is the localhost identity hop inside the sandbox: the harness
// points its provider config at it, and it forwards every request to
// factory-gateway under the task identity. The projected ServiceAccount JWT
// is re-read from TokenFile on every request because the kubelet rotates that
// file and harnesses have no way to attach it themselves (architecture 6.3).
type IdentityProxy struct {
	GatewayURL string
	TokenFile  string
	HTTP       *http.Client // nil = no timeout, streaming-safe
	// Step is the session's prompt step (TaskBrief.Step), forwarded as
	// X-Factory-Step. The gateway reads it only to pick the step's pinned
	// texts, so the agent cannot raise its standing by forging the header.
	Step string
	// Workspace is the clone the session works in: a file_proofs call
	// names each test by its path there, and the proxy sends the file
	// (fillProofs).
	Workspace string
}

// maxRPC bounds the JSON-RPC request the proxy reads to fill a
// file_proofs call; a larger one passes as it came.
const maxRPC = 1 << 20

// fillProofs is body, an MCP JSON-RPC request, with each proof of a
// file_proofs call given the code of the file its path names in
// workspace (proofCode); any other request, a batch among them, is body
// as it is.
func fillProofs(body []byte, workspace string) []byte {
	var rpc map[string]json.RawMessage
	var call struct {
		Method string `json:"method"`
		Params struct {
			Name      string `json:"name"`
			Arguments struct {
				Proofs []map[string]json.RawMessage `json:"proofs"`
			} `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &rpc) != nil || json.Unmarshal(body, &call) != nil || call.Method != "tools/call" || call.Params.Name != policy.ToolFileProofs {
		return body
	}
	var params, args map[string]json.RawMessage
	if json.Unmarshal(rpc["params"], &params) != nil || json.Unmarshal(params["arguments"], &args) != nil {
		return body
	}
	for _, proof := range call.Params.Arguments.Proofs {
		if proof == nil {
			continue
		}
		var path string
		_ = json.Unmarshal(proof["path"], &path)
		proof["code"], _ = json.Marshal(proofCode(workspace, path))
	}
	var err error
	if args["proofs"], err = json.Marshal(call.Params.Arguments.Proofs); err != nil {
		return body
	}
	if params["arguments"], err = json.Marshal(args); err != nil {
		return body
	}
	if rpc["params"], err = json.Marshal(params); err != nil {
		return body
	}
	out, err := json.Marshal(rpc)
	if err != nil {
		return body
	}
	return out
}

// proofCode is the file at path in workspace, at most one byte past
// policy.MaxProofCode: a clean relative path to a regular file whose
// links resolve inside workspace. Any other path reads as "", which the
// filing refuses by the path.
func proofCode(workspace, path string) string {
	if !filepath.IsLocal(path) {
		return ""
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return ""
	}
	file, err := filepath.EvalSymlinks(filepath.Join(root, path))
	if err != nil {
		return ""
	}
	if rel, err := filepath.Rel(root, file); err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	if st, err := os.Stat(file); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	// non-blocking, so a pipe put in the file's place after the check
	// cannot hold the open
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- a regular file under the session's own workspace, checked above
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, policy.MaxProofCode+1))
	if err != nil {
		return ""
	}
	return string(b)
}

func (p *IdentityProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The agent process is the caller here, not a trusted harness component:
	// only origin-form request lines (path[?query], no scheme or host of
	// their own) are ever forwarded, so the destination host below is always
	// the fixed, deployment-configured GatewayURL, never something the agent
	// can redirect by shaping its request.
	if r.URL.IsAbs() || r.URL.Host != "" {
		http.Error(w, "absolute-form request target rejected", http.StatusBadRequest)
		return
	}

	token, err := readToken(p.TokenFile)
	if err != nil {
		http.Error(w, "task identity unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return
	}

	body := io.Reader(r.Body)
	if r.Method == http.MethodPost && r.URL.Path == "/mcp" && p.Workspace != "" {
		head, err := io.ReadAll(io.LimitReader(r.Body, maxRPC+1))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body = io.MultiReader(bytes.NewReader(head), r.Body)
		if len(head) <= maxRPC {
			body = bytes.NewReader(fillProofs(head, p.Workspace))
		}
	}

	// host is always the fixed GatewayURL above; only the path/query is
	// request-influenced, and absolute-form targets are rejected above.
	target := strings.TrimSuffix(p.GatewayURL, "/") + r.URL.RequestURI()
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, body) // #nosec G704
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for k, vs := range r.Header {
		switch strings.ToLower(k) {
		case "host", "authorization", "content-length", "connection":
			continue
		}
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if p.Step != "" {
		req.Header.Set("X-Factory-Step", p.Step)
	}

	client := p.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req) // #nosec G704 -- same fixed-host request built above
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for k, vs := range res.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	flushCopy(w, res.Body)
}

// flushCopy streams with per-write flushes so SSE model responses pass
// through unbuffered. A body that breaks off ends the caller's answer
// without its end too, so opencode reads a cut answer as cut.
func flushCopy(w http.ResponseWriter, body io.Reader) {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
