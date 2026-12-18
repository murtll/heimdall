// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

//nolint:testpackage // the flags under test are package state
package imager

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/stretchr/testify/require"

	installerexitcode "github.com/siderolabs/talos/pkg/installer/exitcode"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/version"
)

const (
	testDigest        = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testOverlayDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testCatalog       = `
extensions:
  - name: iscsi-tools
    images:
      - since: v1.15.0-0
        image: example.com/iscsi-tools:v1@` + testDigest + `
overlays:
  - name: rpi_generic
    arch: arm64
    images:
      - since: v1.15.0-0
        image: example.com/sbc-raspberrypi:v1@` + testOverlayDigest + `
`
	testRecipe = `
extensions: [iscsi-tools]
kernelArgs: [console=ttyS0]
meta: [{key: 10, value: "a=b"}]
`
)

func writeFile(t *testing.T, name, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))

	return path
}

// resetFlags restores the package flag state after a test that changed it.
func resetFlags(t *testing.T) {
	t.Helper()

	savedCmd, savedRecipe, savedCatalog, savedTag := cmdFlags, recipeFlags, recipeCatalogFlags, version.Tag

	t.Cleanup(func() {
		cmdFlags, recipeFlags, recipeCatalogFlags, version.Tag = savedCmd, savedRecipe, savedCatalog, savedTag

		for _, name := range customizationFlags {
			rootCmd.Flags().Lookup(name).Changed = false
		}

		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
	})
}

func TestRecipeIDPrintsTheIDWithoutBuilding(t *testing.T) {
	resetFlags(t)

	path := writeFile(t, "recipe.yaml", testRecipe)
	r, err := recipe.Parse([]byte(testRecipe))
	require.NoError(t, err)

	var out bytes.Buffer

	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"recipe", "id", path})

	require.NoError(t, execute())
	require.Equal(t, r.ID()+"\n", out.String())
}

func TestRecipeSetsTheCustomizationFlags(t *testing.T) {
	resetFlags(t)

	version.Tag = "v1.15.0"
	recipeFlags.path = writeFile(t, "recipe.yaml", testRecipe)
	recipeFlags.catalog = writeFile(t, "catalog.yaml", testCatalog)
	cmdFlags.Arch = "amd64"

	require.NoError(t, applyRecipe(rootCmd, "iso"))

	require.Equal(t, []string{"example.com/iscsi-tools:v1@" + testDigest}, cmdFlags.SystemExtensionImages)
	require.Equal(t, []string{"console=ttyS0"}, cmdFlags.ExtraKernelArgs)
	require.Equal(t, []string{"0xa=a=b"}, cmdFlags.MetaValues.GetSlice())
}

func TestRecipeIsRejectedWithAReason(t *testing.T) {
	tests := []struct {
		name    string
		recipe  string
		flag    string
		profile string
		wantErr string
	}{
		{
			name:    "cannot be combined with an extension flag",
			recipe:  testRecipe,
			flag:    "system-extension-image",
			profile: "iso",
			wantErr: "--recipe cannot be combined with --system-extension-image",
		},
		{
			name:    "needs a profile name",
			recipe:  testRecipe,
			profile: "-",
			wantErr: "--recipe needs a profile name",
		},
		{
			name:    "names an extension the catalog does not know",
			recipe:  "extensions: [drbd]",
			profile: "iso",
			wantErr: `no extension named "drbd"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetFlags(t)

			version.Tag = "v1.15.0"
			recipeFlags.path = writeFile(t, "recipe.yaml", tt.recipe)
			recipeFlags.catalog = writeFile(t, "catalog.yaml", testCatalog)

			if tt.flag != "" {
				require.NoError(t, rootCmd.Flags().Set(tt.flag, "example.com/x@"+testDigest))
			}

			err := applyRecipe(rootCmd, tt.profile)
			require.Error(t, err)
			require.True(t, strings.Contains(err.Error(), tt.wantErr), "error %q does not contain %q", err, tt.wantErr)
			require.Equal(t, constants.ExitInvalidInput, installerexitcode.Resolve(err))
		})
	}
}

func TestRecipeCatalogPrintsThePinnedRefs(t *testing.T) {
	resetFlags(t)

	recipeFlags.catalog = writeFile(t, "catalog.yaml", testCatalog)

	var out bytes.Buffer

	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"recipe", "catalog", "--version", "v1.15.0"})

	require.NoError(t, execute())
	require.Equal(t,
		"example.com/iscsi-tools:v1@"+testDigest+"\nexample.com/sbc-raspberrypi:v1@"+testOverlayDigest+"\n",
		out.String(),
	)
}

func TestRecipeCatalogPrintsJSON(t *testing.T) {
	resetFlags(t)

	recipeFlags.catalog = writeFile(t, "catalog.yaml", testCatalog)

	var out bytes.Buffer

	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"recipe", "catalog", "--version", "v1.15.0", "--format", "json"})

	require.NoError(t, execute())

	var export struct {
		Extensions []struct {
			Name  string `json:"name"`
			Image string `json:"image"`
		} `json:"extensions"`
		Overlays []struct {
			Name  string `json:"name"`
			Image string `json:"image"`
		} `json:"overlays"`
	}

	require.NoError(t, json.Unmarshal(out.Bytes(), &export))

	require.Len(t, export.Extensions, 1)
	require.Equal(t, "iscsi-tools", export.Extensions[0].Name)
	require.Equal(t, "example.com/iscsi-tools:v1@"+testDigest, export.Extensions[0].Image)

	require.Len(t, export.Overlays, 1)
	require.Equal(t, "rpi_generic", export.Overlays[0].Name)
	require.Equal(t, "example.com/sbc-raspberrypi:v1@"+testOverlayDigest, export.Overlays[0].Image)
}

func TestRecipeCatalogFiltersByKind(t *testing.T) {
	for _, tt := range []struct {
		kind string
		want string
	}{
		{kind: "extension", want: "example.com/iscsi-tools:v1@" + testDigest + "\n"},
		{kind: "overlay", want: "example.com/sbc-raspberrypi:v1@" + testOverlayDigest + "\n"},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			resetFlags(t)

			recipeFlags.catalog = writeFile(t, "catalog.yaml", testCatalog)

			var out bytes.Buffer

			rootCmd.SetOut(&out)
			rootCmd.SetArgs([]string{"recipe", "catalog", "--version", "v1.15.0", "--kind", tt.kind})

			require.NoError(t, execute())
			require.Equal(t, tt.want, out.String())
		})
	}
}

func TestRecipeCatalogSkipsAVersionWithoutImages(t *testing.T) {
	resetFlags(t)

	recipeFlags.catalog = writeFile(t, "catalog.yaml", testCatalog)

	var out bytes.Buffer

	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"recipe", "catalog", "--version", "v1.14.0"})

	require.NoError(t, execute())
	require.Empty(t, out.String())
}

func TestRecipeCatalogIsRejectedWithAReason(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "version without a v prefix",
			args:    []string{"--version", "1.15.0"},
			wantErr: "is not a semantic version with a v prefix",
		},
		{
			name:    "unknown kind",
			args:    []string{"--version", "v1.15.0", "--kind", "extensions"},
			wantErr: "must be all, extension or overlay",
		},
		{
			name:    "unknown format",
			args:    []string{"--version", "v1.15.0", "--format", "yaml"},
			wantErr: "must be refs or json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetFlags(t)

			recipeFlags.catalog = writeFile(t, "catalog.yaml", testCatalog)

			rootCmd.SetArgs(append([]string{"recipe", "catalog"}, tt.args...))

			err := execute()
			require.ErrorContains(t, err, tt.wantErr)
			require.Equal(t, constants.ExitInvalidInput, installerexitcode.Resolve(err))
		})
	}
}
