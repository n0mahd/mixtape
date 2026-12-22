package hub

import (
	"bufio"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/safefs"
	"golang.org/x/sys/unix"
)

// KeystoreUsage documents `mxtp hub keystore` subcommands.
const KeystoreUsage = `       mxtp hub keystore status               show keystore count and post-quantum status
       mxtp hub keystore list                 the names of the stored MCP keys
       mxtp hub keystore set <name>           store or replace a key (read from stdin, never shown)
       mxtp hub keystore remove <name>        delete a key
       mxtp hub keystore upgrade              upgrade a legacy X25519 keystore to ML-KEM-768 + X25519
       mxtp hub keystore export|backup <file> [--to <age1…>]
                                              back up every key, encrypted to a passphrase or age recipient
       mxtp hub keystore restore|import <file> [--identity <file>]
                                              put the keys from a backup into this hub's keystore`

func termiosIoctls() (getReq, setReq uint, ok bool) {
	switch runtime.GOOS {
	case "linux":
		return 0x5401, 0x5402, true // TCGETS, TCSETS
	case "darwin", "freebsd", "openbsd", "netbsd", "dragonfly":
		return 0x40487413, 0x80487414, true // TIOCGETA, TIOCSETA
	default:
		return 0, 0, false
	}
}

func fdFromReader(r io.Reader) (int, bool) {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return 0, false
	}
	raw := f.Fd()
	if raw > math.MaxInt {
		return 0, false
	}
	return int(raw), true
}

// Package-level hooks so tests can exercise interactive TTY no-echo and
// double-entry confirmation paths without requiring a host PTY.
var (
	isTerminalReader = defaultIsTerminalReader
	readTTYPassword  = defaultReadTTYPassword
)

func defaultIsTerminalReader(r io.Reader) bool {
	fd, ok := fdFromReader(r)
	if !ok {
		return false
	}
	getReq, _, supported := termiosIoctls()
	if !supported {
		return false
	}
	_, err := unix.IoctlGetTermios(fd, getReq)
	return err == nil
}

func defaultReadTTYPassword(r io.Reader) ([]byte, error) {
	fd, ok := fdFromReader(r)
	if !ok {
		return nil, errors.New("stdin is not a terminal")
	}
	getReq, setReq, supported := termiosIoctls()
	if !supported {
		return nil, errors.New("terminal password reading is unsupported on this OS")
	}
	oldState, err := unix.IoctlGetTermios(fd, getReq)
	if err != nil {
		return nil, err
	}
	newState := *oldState
	newState.Lflag &^= unix.ECHO
	newState.Lflag |= unix.ICANON | unix.ISIG
	newState.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, setReq, &newState); err != nil {
		return nil, err
	}
	defer func() {
		ignoreErr(unix.IoctlSetTermios(fd, setReq, oldState))
	}()

	var out []byte
	var one [1]byte
	for {
		n, rerr := unix.Read(fd, one[:])
		if errors.Is(rerr, unix.EINTR) {
			continue
		}
		if rerr != nil {
			for i := range out {
				out[i] = 0
			}
			return nil, rerr
		}
		if n == 0 || one[0] == '\n' || one[0] == '\r' {
			break
		}
		out = append(out, one[0])
	}
	return out, nil
}

func readSecretLine(stdin io.Reader, stderr io.Writer, prompt string) (*mcrypto.SecretBytes, error) {
	if prompt != "" {
		_, pErr := fmt.Fprint(stderr, prompt)
		ignoreErr(pErr)
	}
	if isTerminalReader(stdin) {
		raw, err := readTTYPassword(stdin)
		_, nlErr := fmt.Fprintln(stderr)
		ignoreErr(nlErr)
		if err != nil {
			return nil, fmt.Errorf("couldn't read from the terminal: %w", err)
		}
		sec := mcrypto.NewSecretBytes(raw)
		for i := range raw {
			raw[i] = 0
		}
		if len(sec.Bytes()) == 0 {
			sec.Zero()
			return nil, errors.New("empty secret input")
		}
		return sec, nil
	}
	reader := bufio.NewReader(stdin)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("couldn't read secret input: %w", err)
	}
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" {
		return nil, errors.New("empty secret input")
	}
	return mcrypto.NewSecretBytes([]byte(trimmed)), nil
}

func readNewPassphrase(stdin io.Reader, stderr io.Writer) (*mcrypto.SecretBytes, error) {
	first, err := readSecretLine(stdin, stderr, "Backup passphrase: ")
	if err != nil {
		return nil, err
	}
	if isTerminalReader(stdin) {
		again, err := readSecretLine(stdin, stderr, "Again: ")
		if err != nil {
			first.Zero()
			return nil, err
		}
		same := subtle.ConstantTimeCompare(first.Bytes(), again.Bytes()) == 1
		again.Zero()
		if !same {
			first.Zero()
			return nil, errors.New("the passphrases differ; nothing was written")
		}
	}
	return first, nil
}

func parseOptionalFlag(args []string, name string) (string, error) {
	if len(args) == 0 {
		return "", nil
	}
	if len(args) == 2 && args[0] == name {
		return args[1], nil
	}
	return "", fmt.Errorf("expected %s <value> or nothing\n%s", name, KeystoreUsage)
}

// RunKeystore executes `mxtp hub keystore <args>` against stateDir.
func RunKeystore(stateDir string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		writeLine(stdout, KeystoreUsage)
		return nil
	}
	cmd := args[0]
	ks, err := keystore.OpenOrInit(stateDir)
	if err != nil {
		return err
	}
	switch cmd {
	case "status":
		names, lErr := ks.List()
		if lErr != nil {
			return lErr
		}
		pq, pqErr := ks.IsPostQuantum()
		if pqErr != nil {
			return pqErr
		}
		mode := "legacy X25519 (run `mxtp hub keystore upgrade`)"
		if pq {
			mode = "hybrid post-quantum (ML-KEM-768 + X25519)"
		}
		writeLine(stdout, fmt.Sprintf("Keystore: %s", ks.Dir()))
		writeLine(stdout, fmt.Sprintf("Identity: %s", mode))
		writeLine(stdout, fmt.Sprintf("Keys:     %d", len(names)))
		return nil

	case "list":
		if len(args) != 1 {
			return fmt.Errorf("list takes no arguments\n%s", KeystoreUsage)
		}
		names, lErr := ks.List()
		if lErr != nil {
			return lErr
		}
		for _, n := range names {
			writeLine(stdout, n)
		}
		return nil

	case "set":
		if len(args) != 2 {
			return fmt.Errorf("set takes a key name\n%s", KeystoreUsage)
		}
		name := args[1]
		if !keystore.ValidName(name) {
			return keystore.ErrBadName
		}
		sec, rErr := readSecretLine(stdin, stderr, fmt.Sprintf("Key for %s: ", name))
		if rErr != nil {
			return rErr
		}
		defer sec.Zero()
		replaced := ks.Exists(name)
		if sErr := ks.Set(name, sec); sErr != nil {
			return sErr
		}
		verb := "Stored"
		if replaced {
			verb = "Replaced"
		}
		writeLine(stdout, fmt.Sprintf("%s %s. It is never shown again.", verb, name))
		return nil

	case "remove":
		if len(args) != 2 {
			return fmt.Errorf("remove takes a key name\n%s", KeystoreUsage)
		}
		name := args[1]
		deleted, dErr := ks.Delete(name)
		if dErr != nil {
			return dErr
		}
		if !deleted {
			return fmt.Errorf("there is no key named %s", name)
		}
		writeLine(stdout, fmt.Sprintf("Removed %s.", name))
		return nil

	case "upgrade":
		if len(args) != 1 {
			return fmt.Errorf("upgrade takes no arguments\n%s", KeystoreUsage)
		}
		upgraded, uErr := ks.UpgradeToPQ()
		if uErr != nil {
			return uErr
		}
		if upgraded {
			writeLine(stdout, "Upgraded keystore to hybrid post-quantum (ML-KEM-768 + X25519).")
		} else {
			writeLine(stdout, "Keystore is already using hybrid post-quantum (ML-KEM-768 + X25519).")
		}
		return nil

	case "export", "backup":
		if len(args) < 2 {
			return fmt.Errorf("%s requires a destination file path\n%s", cmd, KeystoreUsage)
		}
		file := args[1]
		recipient, fErr := parseOptionalFlag(args[2:], "--to")
		if fErr != nil {
			return fErr
		}
		var target keystore.BackupTo
		if recipient != "" {
			target = keystore.BackupToRecipient{Recipient: recipient}
		} else {
			pass, rErr := readNewPassphrase(stdin, stderr)
			if rErr != nil {
				return rErr
			}
			defer pass.Zero()
			target = keystore.BackupToPassphrase{Passphrase: pass}
		}
		bundle, count, eErr := ks.Export(target)
		if eErr != nil {
			return eErr
		}
		f, oErr := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- user-specified backup file path
		if oErr != nil {
			return fmt.Errorf("can't create %s (it must not exist yet): %w", file, oErr)
		}
		if _, wErr := f.Write(bundle); wErr != nil {
			ignoreErr(f.Close())
			return fmt.Errorf("can't write %s: %w", file, wErr)
		}
		if sErr := f.Sync(); sErr != nil {
			ignoreErr(f.Close())
			return fmt.Errorf("can't sync %s: %w", file, sErr)
		}
		if cErr := f.Close(); cErr != nil {
			return fmt.Errorf("can't close %s: %w", file, cErr)
		}
		suffix := "s"
		if count == 1 {
			suffix = ""
		}
		writeLine(stdout, fmt.Sprintf("Wrote %d key%s to %s, encrypted. Keep it off this machine.", count, suffix, file))
		return nil

	case "restore", "import":
		if len(args) < 2 {
			return fmt.Errorf("%s requires a backup file path\n%s", cmd, KeystoreUsage)
		}
		file := args[1]
		idPath, fErr := parseOptionalFlag(args[2:], "--identity")
		if fErr != nil {
			return fErr
		}
		var with keystore.RestoreWith
		if idPath != "" {
			rawID, rErr := safefs.ReadBoundedRegular(idPath, 64*1024)
			if rErr != nil {
				return fmt.Errorf("can't read %s: %w", idPath, rErr)
			}
			secID := mcrypto.NewSecretBytes(rawID)
			defer secID.Zero()
			with = keystore.RestoreWithIdentity{Identity: secID}
		} else {
			pass, rErr := readSecretLine(stdin, stderr, "Backup passphrase: ")
			if rErr != nil {
				return rErr
			}
			defer pass.Zero()
			with = keystore.RestoreWithPassphrase{Passphrase: pass}
		}
		bundle, rErr := safefs.ReadBoundedRegular(file, 32*1024*1024)
		if rErr != nil {
			return fmt.Errorf("can't read %s: %w", file, rErr)
		}
		names, resErr := ks.Restore(bundle, with)
		if resErr != nil {
			return resErr
		}
		suffix := "s"
		if len(names) == 1 {
			suffix = ""
		}
		writeLine(stdout, fmt.Sprintf("Restored %d key%s: %s", len(names), suffix, strings.Join(names, ", ")))
		return nil

	default:
		return fmt.Errorf("unknown keystore command %q\n%s", cmd, KeystoreUsage)
	}
}
