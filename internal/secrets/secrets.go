// Package secrets decrypts SOPS Encrypted Secrets with the age keys of the Application's Host.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/getsops/sops/v3"
	"github.com/getsops/sops/v3/aes"
	sopsage "github.com/getsops/sops/v3/age"
	"github.com/getsops/sops/v3/cmd/sops/common"
	"github.com/getsops/sops/v3/cmd/sops/formats"
	"github.com/getsops/sops/v3/config"
	"github.com/getsops/sops/v3/keyservice"
	"github.com/getsops/sops/v3/version"
	"google.golang.org/grpc"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/infolder"
)

// Decryptor decrypts with the identities passed to each call. It never reads SOPS_AGE_KEY* from the
// environment: the data key is unwrapped by ageKeys, a key service client holding just those identities,
// so concurrent calls with different keys cannot see each other's keys and no process state is touched.
type Decryptor struct{}

var _ domain.Secrets = Decryptor{}

func formatFor(name string) formats.Format {
	switch strings.TrimPrefix(filepath.Ext(name), ".") {
	case "env", "dotenv":
		return formats.Dotenv
	case "yaml", "yml":
		return formats.Yaml
	case "json":
		return formats.Json
	case "ini":
		return formats.Ini
	}
	return formats.Binary
}

// Encrypted reports whether the file named name is an Encrypted Secret (x.sops.env), not SOPS's own .sops.yaml,
// which an Application at the repository's root has too.
func Encrypted(name string) bool { return strings.Contains(name, ".sops.") && name != sopsConfig }

// DecryptedName is the name an Encrypted Secret's file decrypts to, its first ".sops." made "." (app.sops.env →
// app.env): the one rule for decrypting, the work dir, the restore and the render's bind-mount check (Q327).
func DecryptedName(name string) string { return strings.Replace(name, ".sops.", ".", 1) }

func (Decryptor) DecryptDir(dir string, identities []string) ([]string, error) {
	var ids sopsage.ParsedIdentities
	if err := ids.Import(identities...); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var written []string
	err = filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.Type().IsRegular() || !Encrypted(e.Name()) {
			return nil
		}
		out := filepath.Join(filepath.Dir(path), DecryptedName(e.Name()))
		rel, _ := filepath.Rel(dir, path)
		// through root: a FIFO, or a link out of the folder, a container swapped in since the walk is refused (Q572)
		data, err := infolder.ReadIn(root, rel)
		if err != nil {
			return err
		}
		plain, err := decryptData(data, formatFor(out), ids, rel)
		if err != nil {
			return err
		}
		if err := writeInPlace(root, filepath.Join(filepath.Dir(rel), filepath.Base(out)), plain); err != nil {
			return err
		}
		written = append(written, out)
		afterDecrypt()
		// the containers read the plaintext; the encrypted copy stays in Git, where it belongs. Through root: a folder
		// swapped for a link since removes nothing outside (Q572)
		return root.Remove(rel)
	})
	return written, err
}

// afterDecrypt runs between a file's decrypted copy written and its encrypted one removed; tests change the folder there.
var afterDecrypt = func() {}

// Encrypt encrypts plain for the age recipients as a SOPS file named name ("x.sops.env"): the format comes
// from the decrypted name's extension, as DecryptDir reads it back. Used by omegacd import; the result is a
// regular SOPS file the sops CLI opens too.
func Encrypt(plain []byte, name string, recipients []string) ([]byte, error) {
	return EncryptKeys(plain, name, recipients, "")
}

// EncryptKeys is Encrypt with only the values whose keys match encryptedRegex encrypted, SOPS's encrypted_regex (all
// when ""): the rest stays readable in Git, as omegacd.sops.yaml's settings do (Q394). The MAC covers every value.
func EncryptKeys(plain []byte, name string, recipients []string, encryptedRegex string) ([]byte, error) {
	if len(recipients) == 0 {
		return nil, errors.New("encrypt: no age recipient")
	}
	group, err := ageGroup(recipients)
	if err != nil {
		return nil, fmt.Errorf("encrypt: %w", err)
	}
	store := common.StoreForFormat(formatFor(DecryptedName(name)), config.NewStoresConfig())
	branches, err := store.LoadPlainFile(plain)
	if err != nil {
		return nil, fmt.Errorf("encrypt %s: %w", name, err)
	}
	tree := sops.Tree{Branches: branches, Metadata: sops.Metadata{KeyGroups: []sops.KeyGroup{group}, Version: version.Version,
		EncryptedRegex: encryptedRegex}}
	dataKey, errs := tree.GenerateDataKeyWithKeyServices([]keyservice.KeyServiceClient{keyservice.NewLocalClient()})
	if len(errs) > 0 { // coverage: unreachable, age recipients just parsed always wrap a key
		return nil, fmt.Errorf("encrypt %s: %v", name, errors.Join(errs...))
	}
	if err := common.EncryptTree(common.EncryptTreeOpts{DataKey: dataKey, Tree: &tree, Cipher: aes.NewCipher()}); err != nil { // coverage: unreachable, a tree just loaded and a new key
		return nil, fmt.Errorf("encrypt %s: %w", name, err)
	}
	return store.EmitEncryptedFile(tree)
}

// ageGroup is one SOPS key group of age recipients.
func ageGroup(recipients []string) (sops.KeyGroup, error) {
	keys, err := sopsage.MasterKeysFromRecipients(strings.Join(recipients, ","))
	if err != nil {
		return nil, err
	}
	group := make(sops.KeyGroup, len(keys))
	for i, k := range keys {
		group[i] = k
	}
	return group, nil
}

// Keys lists the key names of an encrypted SOPS file, never a value (Q208): SOPS encrypts values only, so the names
// are readable in Git and nothing is decrypted. Nested keys read as paths ("db.host"), list items by index
// ("hosts.0"); comments are left out. A binary file has no keys: none.
func Keys(encrypted []byte, name string) ([]string, error) {
	format := formatFor(DecryptedName(name))
	if format == formats.Binary {
		return nil, nil
	}
	tree, err := common.StoreForFormat(format, config.NewStoresConfig()).LoadEncryptedFile(encrypted)
	if err != nil {
		return nil, fmt.Errorf("read the keys of %s: %w", name, err)
	}
	var keys []string
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case sops.TreeBranch:
			for _, it := range v {
				if _, comment := it.Key.(sops.Comment); !comment {
					walk(joinKey(path, fmt.Sprint(it.Key)), it.Value)
				}
			}
		case []any:
			for i, x := range v {
				walk(joinKey(path, strconv.Itoa(i)), x)
			}
		default:
			keys = append(keys, path)
		}
	}
	for _, b := range tree.Branches {
		walk("", b)
	}
	return keys, nil
}

func joinKey(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// decryptData is decrypt.DataWithFormat with our key service instead of the environment-reading local one.
func decryptData(data []byte, format formats.Format, ids sopsage.ParsedIdentities, name string) ([]byte, error) {
	store := common.StoreForFormat(format, config.NewStoresConfig())
	tree, err := store.LoadEncryptedFile(data)
	if err != nil {
		return nil, fmt.Errorf("decrypt %s: %w", name, err)
	}
	key, err := tree.Metadata.GetDataKeyWithKeyServices([]keyservice.KeyServiceClient{ageKeys(ids)}, nil)
	if err != nil {
		wk := &domain.WrongKeyError{File: name}
		for _, g := range tree.Metadata.KeyGroups {
			for _, k := range g {
				wk.Recipients = append(wk.Recipients, k.ToString())
			}
		}
		return nil, wk
	}
	cipher := aes.NewCipher()
	mac, err := tree.Decrypt(key, cipher)
	if err != nil {
		return nil, fmt.Errorf("decrypt %s: %w", name, err)
	}
	original, err := cipher.Decrypt(tree.Metadata.MessageAuthenticationCode, key, tree.Metadata.LastModified.Format(time.RFC3339))
	if err != nil || original != mac {
		return nil, fmt.Errorf("decrypt %s: integrity check failed (MAC mismatch)", name)
	}
	return store.EmitPlainFile(tree.Branches)
}

// ageKeys unwraps age-encrypted SOPS data keys with exactly these identities.
type ageKeys sopsage.ParsedIdentities

func (k ageKeys) Decrypt(_ context.Context, req *keyservice.DecryptRequest, _ ...grpc.CallOption) (*keyservice.DecryptResponse, error) {
	ak := req.Key.GetAgeKey()
	if ak == nil || len(k) == 0 { // with no identities, MasterKey.Decrypt would fall back to the environment
		return nil, errors.New("no matching age identity")
	}
	mk := &sopsage.MasterKey{Recipient: ak.Recipient, EncryptedKey: string(req.Ciphertext)}
	sopsage.ParsedIdentities(k).ApplyToMasterKey(mk)
	plain, err := mk.Decrypt()
	if err != nil {
		return nil, err
	}
	return &keyservice.DecryptResponse{Plaintext: plain}, nil
}

func (ageKeys) Encrypt(context.Context, *keyservice.EncryptRequest, ...grpc.CallOption) (*keyservice.EncryptResponse, error) {
	// coverage: unreachable, decrypting never calls it
	return nil, errors.New("encryption is not supported")
}

// writeInPlace truncates and rewrites so the inode survives for existing bind mounts, and root keeps it all inside the
// folder. What stands at name and is neither a file nor a folder (a link an earlier Revision left, a pipe a container
// made) is replaced; a folder fails, as it may hold files from Git.
func writeInPlace(root *os.Root, name string, data []byte) error {
	if fi, err := root.Lstat(name); err == nil && !fi.Mode().IsRegular() && !fi.IsDir() {
		if err := root.Remove(name); err != nil {
			return err
		}
	}
	// what stands there now may not be what the Lstat saw: a container may have swapped a FIFO in (Q572)
	f, err := infolder.Open(root.OpenFile, name, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil { // coverage: unreachable, a file just opened for writing
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil { // coverage: unreachable, a file just opened for writing
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil { // coverage: unreachable, a file just opened for writing; only a full disk fails
		f.Close()
		return err
	}
	return f.Close()
}
