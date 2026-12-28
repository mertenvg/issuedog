package appkey

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// HubTokenName is the hub's worker token's file name in the daemon's state
// directory, which a hub-connected daemon reads in place of the App's key.
const HubTokenName = "hub-token"

// HubTokenPath is where the daemon keeps the worker token: HubTokenName in
// stateDir.
func HubTokenPath(stateDir string) string {
	return filepath.Join(stateDir, HubTokenName)
}

// maxHubTokenSize bounds the input. A worker token is far shorter.
const maxHubTokenSize = 4 << 10

// ImportHubToken writes the worker token read from r, without its
// surrounding whitespace, to path with mode 0600, as Import writes the key.
// An empty token is refused before anything is written, so it leaves any
// old file.
func ImportHubToken(path string, r io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(r, maxHubTokenSize+1))
	if err != nil {
		return fmt.Errorf("hub token %s: reading the input: %w", path, err)
	}
	if len(data) > maxHubTokenSize {
		return fmt.Errorf("hub token %s: input is over %d bytes", path, maxHubTokenSize)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return fmt.Errorf("hub token %s: input is empty", path)
	}
	return writePrivate("hub token", path, ".hub-token-*.tmp", []byte(token))
}

// LoadHubToken reads the worker token at path, with the owner and mode
// checks Load makes of the key, and returns it without its surrounding
// whitespace. An empty file is an error.
func LoadHubToken(path string) (string, error) {
	return loadHubToken(path, os.Getuid())
}

func loadHubToken(path string, uid int) (string, error) {
	data, err := readPrivate("hub token", path, uid)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("hub token %s: the file is empty", path)
	}
	return token, nil
}
