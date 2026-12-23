package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Builder integrates optional local Node/LibreOffice toolchains under runtimeDir
// (default /opt/chartes-runtime) so React artifacts compile into zero-CDN single-file
// Vite + Tailwind + shadcn/ui + Lucide + Recharts bundles, and Office exports use
// pptxgenjs + docx-js (+ optional LibreOffice recalc/visual QA when installed).
type Builder struct {
	runtimeDir string
	reactMu    sync.Mutex
}

func New(runtimeDir string) *Builder {
	if strings.TrimSpace(runtimeDir) == "" {
		runtimeDir = os.Getenv("CHARTES_RUNTIME_DIR")
	}
	if strings.TrimSpace(runtimeDir) == "" {
		runtimeDir = "/opt/chartes-runtime"
	}
	return &Builder{runtimeDir: runtimeDir}
}

func (b *Builder) HasReactStudio() bool {
	if b == nil {
		return false
	}
	_, err1 := os.Stat(filepath.Join(b.runtimeDir, "react-studio", "node_modules", "vite"))
	_, err2 := os.Stat(filepath.Join(b.runtimeDir, "build-react.mjs"))
	return err1 == nil && err2 == nil
}

func (b *Builder) HasOfficeNode() bool {
	if b == nil {
		return false
	}
	_, err1 := os.Stat(filepath.Join(b.runtimeDir, "office", "node_modules", "pptxgenjs"))
	_, err2 := os.Stat(filepath.Join(b.runtimeDir, "office", "build-pptx.mjs"))
	return err1 == nil && err2 == nil
}

func (b *Builder) HasLibreOffice() bool {
	_, err1 := exec.LookPath("soffice")
	_, err2 := exec.LookPath("pdftoppm")
	return err1 == nil && err2 == nil
}

func (b *Builder) Capabilities() map[string]bool {
	return map[string]bool{
		"react_shadcn_vite": b.HasReactStudio(),
		"office_pptxgenjs":  b.HasOfficeNode(),
		"office_docxjs":     b.HasOfficeNode(),
		"libreoffice_qa":    b.HasLibreOffice(),
	}
}

// CompileReact builds a single TSX/JSX component into a single self-contained HTML bundle
// with Tailwind, 40+ shadcn/ui components, lucide-react, and recharts inlined.
func (b *Builder) CompileReact(ctx context.Context, tsxCode string) (string, error) {
	return b.CompileReactFiles(ctx, tsxCode, nil)
}

// CompileReactFiles builds a single-file or multi-file React/TS project (including optional
// extra package.json dependencies) into a self-contained HTML bundle.
func (b *Builder) CompileReactFiles(ctx context.Context, entryTSX string, files map[string]string) (string, error) {
	if !b.HasReactStudio() {
		return "", fmt.Errorf("react-studio runtime not installed in %s", b.runtimeDir)
	}
	b.reactMu.Lock()
	defer b.reactMu.Unlock()

	tmpDir, err := os.MkdirTemp("", "chartes-react-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	outFile := filepath.Join(tmpDir, "bundle.html")
	var inFile string
	if len(files) > 0 {
		inFile = filepath.Join(tmpDir, "manifest.json")
		raw, _ := json.Marshal(map[string]any{
			"entry": entryTSX,
			"files": files,
		})
		if err := os.WriteFile(inFile, raw, 0o644); err != nil {
			return "", err
		}
	} else {
		inFile = filepath.Join(tmpDir, "App.tsx")
		if err := os.WriteFile(inFile, []byte(entryTSX), 0o644); err != nil {
			return "", err
		}
	}

	timeout := 45 * time.Second
	if _, hasPkg := files["package.json"]; hasPkg {
		timeout = 90 * time.Second
	}
	buildCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(buildCtx, "node", filepath.Join(b.runtimeDir, "build-react.mjs"), inFile, outFile)
	cmd.Dir = filepath.Join(b.runtimeDir, "react-studio")
	cmd.Env = append(os.Environ(), "CHARTES_REACT_STUDIO="+filepath.Join(b.runtimeDir, "react-studio"))
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if len(msg) > 1600 {
			msg = msg[len(msg)-1600:]
		}
		return "", fmt.Errorf("vite react build failed: %v\n%s", err, msg)
	}
	htmlBytes, err := os.ReadFile(outFile)
	if err != nil {
		return "", fmt.Errorf("read bundle: %w", err)
	}
	return string(htmlBytes), nil
}

// BuildPPTXNode builds a structured themed presentation using pptxgenjs + Anthropic apply_theme.js.
func (b *Builder) BuildPPTXNode(ctx context.Context, title, content string) ([]byte, error) {
	if !b.HasOfficeNode() {
		return nil, fmt.Errorf("office node runtime not installed")
	}
	tmpDir, err := os.MkdirTemp("", "chartes-pptx-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	payload, _ := json.Marshal(map[string]string{"title": title, "content": content})
	inFile := filepath.Join(tmpDir, "input.json")
	outFile := filepath.Join(tmpDir, "deck.pptx")
	if err := os.WriteFile(inFile, payload, 0o644); err != nil {
		return nil, err
	}

	buildCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(buildCtx, "node", filepath.Join(b.runtimeDir, "office", "build-pptx.mjs"), inFile, outFile)
	cmd.Dir = filepath.Join(b.runtimeDir, "office")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("pptxgenjs build failed: %v (%s)", err, strings.TrimSpace(out.String()))
	}
	return os.ReadFile(outFile)
}

// BuildDOCXNode builds a polished US Letter Word document using docx-js.
func (b *Builder) BuildDOCXNode(ctx context.Context, title, content string) ([]byte, error) {
	if !b.HasOfficeNode() {
		return nil, fmt.Errorf("office node runtime not installed")
	}
	tmpDir, err := os.MkdirTemp("", "chartes-docx-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	payload, _ := json.Marshal(map[string]string{"title": title, "content": content})
	inFile := filepath.Join(tmpDir, "input.json")
	outFile := filepath.Join(tmpDir, "doc.docx")
	if err := os.WriteFile(inFile, payload, 0o644); err != nil {
		return nil, err
	}

	buildCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(buildCtx, "node", filepath.Join(b.runtimeDir, "office", "build-docx.mjs"), inFile, outFile)
	cmd.Dir = filepath.Join(b.runtimeDir, "office")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("docx-js build failed: %v (%s)", err, strings.TrimSpace(out.String()))
	}
	return os.ReadFile(outFile)
}
