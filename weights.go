package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultID          = "Qwen3-0.6B-Q8_0"
	weightsURL         = "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/23749fefcc72300e3a2ad315e1317431b06b590a/Qwen3-0.6B-Q8_0.gguf"
	weightsHash        = "9465e63a22add5354d9bb4b99e90117043c7124007664907259bd16d043bb031"
	weightsBytes int64 = 639446688
)

type selection struct {
	Path string `json:"path"`
	SHA  string `json:"sha256"`
}

func modelHome() (string, error) {
	if d, ok := os.LookupEnv("Q0_MODEL_HOME"); ok {
		if !filepath.IsAbs(d) {
			return "", errors.New("Q0_MODEL_HOME must be an absolute directory")
		}
		return filepath.Clean(d), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "q0"), nil
}

func (sel selection) name() string {
	if sel.SHA == weightsHash {
		return defaultID
	}
	return "gguf-" + sel.SHA[:12]
}

func selected() (selection, error) {
	dir, err := modelHome()
	if err != nil {
		return selection{}, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "model.json"))
	if errors.Is(err, os.ErrNotExist) {
		return standard(dir), nil
	}
	if err != nil {
		return selection{}, err
	}
	var sel selection
	if json.Unmarshal(b, &sel) != nil || !filepath.IsAbs(sel.Path) || len(sel.SHA) != 64 {
		return selection{}, errors.New("invalid model configuration, use q0 model use default to reset")
	}
	if _, err = hex.DecodeString(sel.SHA); err != nil {
		return selection{}, errors.New("invalid model hash")
	}
	return sel, nil
}

func standard(dir string) selection {
	return selection{filepath.Join(dir, defaultID+".gguf"), weightsHash}
}

func fingerprintModel(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("expected a regular GGUF file")
	}
	var magic [4]byte
	if _, err = io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != "GGUF" {
		return "", errors.New("expected GGUF weights")
	}
	h := sha256.New()
	h.Write(magic[:])
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Write in the destination directory so a partial transfer is never
// visible under the committed name. A failed update keeps the old selection.
func atomicWrite(dst string, write func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dst), ".q0-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = write(f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), dst)
}

func fetchModel(ctx context.Context, target selection) error {
	// A fixed, public GET never contains log data or credentials.
	client := &http.Client{Timeout: 12 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("invalid model redirect")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, weightsURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("model download failed, check connectivity and run q0 model fetch")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("model download HTTP %d", resp.StatusCode)
	}
	return saveDownload(target, resp.Body, weightsBytes)
}

func saveDownload(target selection, body io.Reader, size int64) error {
	return atomicWrite(target.Path, func(w io.Writer) error {
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(body, size+1))
		if err != nil {
			return err
		}
		if n != size || hex.EncodeToString(h.Sum(nil)) != target.SHA {
			return errors.New("model size or SHA-256 mismatch, download discarded")
		}
		return nil
	})
}

func (sel selection) ensure(ctx context.Context) error {
	dir, err := modelHome()
	if err != nil {
		return err
	}
	if _, err = os.Stat(sel.Path); errors.Is(err, os.ErrNotExist) && sel == standard(dir) {
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		lock := sel.Path + ".lock"
		for {
			f, e := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if e == nil {
				f.Close()
				defer os.Remove(lock)
				break
			}
			if !errors.Is(e, os.ErrExist) {
				return e
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("waiting for model download: %w", ctx.Err())
			case <-time.After(350 * time.Millisecond):
			}
		}
		if _, err = os.Stat(sel.Path); errors.Is(err, os.ErrNotExist) {
			return fetchModel(ctx, sel)
		}
	}
	hash, err := fingerprintModel(sel.Path)
	if err != nil {
		return err
	}
	if hash != sel.SHA {
		return errors.New("selected model changed, verify the file and run q0 model use again")
	}
	return nil
}

func modelCommand(args []string) error {
	dir, err := modelHome()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if len(args) == 1 && (args[0] == "status" || args[0] == "fetch") {
		sel, e := selected()
		if e != nil {
			return e
		}
		if args[0] == "fetch" {
			if e = sel.ensure(ctx); e != nil {
				return e
			}
		}
		_, e = os.Stat(sel.Path)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"model": sel.name(), "path": sel.Path, "present": e == nil, "sha256": sel.SHA})
	}
	if len(args) != 2 || args[0] != "use" {
		return errors.New("usage: q0 model status | fetch | use default | use FILE.gguf")
	}
	sel := standard(dir)
	if args[1] != "default" {
		if !strings.EqualFold(filepath.Ext(args[1]), ".gguf") {
			return errors.New("specify a trusted .gguf file or default")
		}
		sel.Path, err = filepath.Abs(args[1])
		if err != nil {
			return err
		}
		sel.SHA, err = fingerprintModel(sel.Path)
		if err != nil {
			return err
		}
	}
	out, err := sel.complete(ctx, "Reply with exactly OK.", `root ::= "OK"`, 12)
	if err != nil {
		return fmt.Errorf("model probe failed, previous selection unchanged: %w", err)
	}
	if out != "OK" {
		return errors.New("model probe failed, previous selection unchanged")
	}
	if err = atomicWrite(filepath.Join(dir, "model.json"), func(w io.Writer) error { return json.NewEncoder(w).Encode(sel) }); err != nil {
		return err
	}
	fmt.Println(sel.name())
	return nil
}
