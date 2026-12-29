package guard

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheCloudsKeysHaveTheirOwnLayers(t *testing.T) {
	const secret, vault = "internal/cloud/secret", "internal/cloud/vault"
	importsOnly(t, "cloud/secret")
	importsOnly(t, "cloud/vault", secret)
	importsOnly(t, "cloud/vault/memory", vault)
	importsOnly(t, "cloud/vault/keyfile", "internal/cloud/privatefile", vault)
	importsOnly(t, "cloud/vault/vaulttest", secret, vault)
	importsOnly(t, "cloud/transport", secret, vault)
	importsOnly(t, "cloud/webhook", secret, vault)
}

// Only a program part that imports the package secret can read a key. A new name in this
// list is a decision about who may see the keys of people.
func TestOnlyTheseReadTheKeysOfPeople(t *testing.T) {
	allowed := []string{"internal/cloud/transport", "internal/cloud/vault", "internal/cloud/vault/vaulttest", "internal/cloud/webhook"}
	var found []string
	for _, top := range []string{"cmd", "internal", "sdk"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			imports, err := fileImports(repoRoot, file)
			if err != nil {
				return err
			}
			if slices.Contains(imports, rootModule+"/internal/cloud/secret") {
				found = append(found, filepath.ToSlash(filepath.Dir(file)))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(found)
	if found = slices.Compact(found); !slices.Equal(found, allowed) {
		t.Errorf("the keys can be read in %v, and only %v may", found, allowed)
	}
}
