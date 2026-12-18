// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

//nolint:testpackage // the list extraction and the registry error mapping are unexported
package artifacts

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	iscsiDigest  = "sha256:5c887effab3457700938b66b4de1ebd89f1c5025f20fd3a07b095d2994eec0fa"
	nfsDigest    = "sha256:95c3fba1190eefbf54a4e969b79ea9db84d36056b913e6d8ab94d995ae482825"
	overlayImage = "ghcr.io/siderolabs/sbc-raspberrypi:v0.3.0"
	overlaySum   = "sha256:6f4e52953e8f7742672f39075610810f5767bfc15347930205a0a7f62175b58e"
	releaseTag   = "v1.15.0"
)

// tarArchive builds the tar archive that the extension and overlay catalogues
// are published as, with one regular file per name and content.
func tarArchive(t *testing.T, files map[string]string) io.Reader {
	t.Helper()

	var buf bytes.Buffer

	w := tar.NewWriter(&buf)

	for name, content := range files {
		require.NoError(t, w.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}))

		_, err := w.Write([]byte(content))
		require.NoError(t, err)
	}

	require.NoError(t, w.Close())

	return &buf
}

func TestExtractExtensionList(t *testing.T) {
	digests := strings.Join([]string{
		"ghcr.io/siderolabs/iscsi-tools:v0.2.0@" + iscsiDigest,
		"ghcr.io/siderolabs/nfs-utils:v0.1.1@" + nfsDigest,
	}, "\n") + "\n"

	descriptions := `"ghcr.io/siderolabs/iscsi-tools:v0.2.0@` + iscsiDigest + `":
  author: Sidero Labs
  description: iSCSI initiator daemon and tools.
"ghcr.io/siderolabs/nfs-utils:v0.1.1":
  author: Sidero Labs
  description: A key without the digest belongs to no entry.
`

	extensions, err := extractExtensionList(tarArchive(t, map[string]string{
		"image-digests":     digests,
		"descriptions.yaml": descriptions,
	}))
	require.NoError(t, err)
	require.Len(t, extensions, 2)

	require.Equal(t, "ghcr.io/siderolabs/iscsi-tools:v0.2.0", extensions[0].TaggedReference.String())
	require.Equal(t, iscsiDigest, extensions[0].Digest)
	require.Equal(t, "Sidero Labs", extensions[0].Author)
	require.Equal(t, "iSCSI initiator daemon and tools.", extensions[0].Description)

	// A description is matched by the whole reference, digest included.
	require.Equal(t, "ghcr.io/siderolabs/nfs-utils:v0.1.1", extensions[1].TaggedReference.String())
	require.Empty(t, extensions[1].Author)
	require.Empty(t, extensions[1].Description)
}

func TestExtractExtensionListNeedsImageDigests(t *testing.T) {
	_, err := extractExtensionList(tarArchive(t, map[string]string{
		"descriptions.yaml": "{}",
	}))
	require.ErrorContains(t, err, "failed to find image-digests file")
}

func TestExtractOverlayList(t *testing.T) {
	overlays, err := extractOverlayList(tarArchive(t, map[string]string{
		"overlays.yaml": `
overlays:
  - name: rpi_generic
    image: ` + overlayImage + `
    digest: ` + overlaySum + `
`,
	}))
	require.NoError(t, err)
	require.Len(t, overlays, 1)

	require.Equal(t, "rpi_generic", overlays[0].Name)
	require.Equal(t, overlayImage, overlays[0].TaggedReference.String())
	require.Equal(t, overlaySum, overlays[0].Digest)
}

func TestExtractOverlayListNeedsTaggedImage(t *testing.T) {
	// The overlay image is a tag, and the digest of the overlay is a field of
	// its own, so a digest in the image field is not a reference the command
	// can print.
	_, err := extractOverlayList(tarArchive(t, map[string]string{
		"overlays.yaml": `
overlays:
  - name: rpi_generic
    image: ghcr.io/siderolabs/sbc-raspberrypi@` + overlaySum + `
    digest: ` + overlaySum + `
`,
	}))
	require.ErrorContains(t, err, "failed to parse tagged reference")
}

func TestExtractOverlayListNeedsOverlaysFile(t *testing.T) {
	_, err := extractOverlayList(tarArchive(t, map[string]string{
		"image-digests": "",
	}))
	require.ErrorContains(t, err, "failed to find overlays.yaml file")
}

// registry returns a registry which publishes the release tag in the
// repository it is asked for when status is http.StatusOK, and answers every
// other manifest request with that status.
func registry(status int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)

			return
		}

		if status == http.StatusOK {
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			w.Header().Set("Content-Length", "2")
			w.Header().Set("Docker-Content-Digest", iscsiDigest)
		}

		w.WriteHeader(status)
	}))
}

func TestCheckReleaseExists(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		wantErr string
	}{
		{
			name:   "published release",
			status: http.StatusOK,
		},
		{
			name:    "unknown tag",
			status:  http.StatusNotFound,
			wantErr: "HeimdallOS has not released " + releaseTag,
		},
		{
			name:    "unreadable catalogue",
			status:  http.StatusForbidden,
			wantErr: "HeimdallOS has not released " + releaseTag,
		},
		{
			name:    "failing registry",
			status:  http.StatusBadRequest,
			wantErr: "failed to check ",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := registry(tt.status)
			defer server.Close()

			repository := strings.TrimPrefix(server.URL, "http://") + "/heimdallos/extensions"

			err := CheckReleaseExists(t.Context(), repository, releaseTag)
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestCheckReleaseExistsNeedsAValidReference(t *testing.T) {
	err := CheckReleaseExists(t.Context(), "ghcr.io/heimdallos/extensions", "not a tag")
	require.ErrorContains(t, err, "failed to parse image reference")
}
