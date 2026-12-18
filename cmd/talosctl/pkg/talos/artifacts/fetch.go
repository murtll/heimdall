// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package artifacts handles manifest traversal for Overalys and Extensions.
package artifacts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"golang.org/x/sync/errgroup"

	"github.com/siderolabs/talos/pkg/machinery/constants"
)

type imageHandler func(ctx context.Context, img v1.Image) error

// FetchTimeout controls overall timeout for fetching artifacts for a release.
const FetchTimeout = 20 * time.Minute

// releaseCheckTimeout bounds the check that a release exists, as it is a
// single request rather than a fetch.
const releaseCheckTimeout = time.Minute

// notReleasedErrorCodes are the registry answers that mean the manifest is not
// there: the tag is unknown, or the registry does not let the caller read it.
var notReleasedErrorCodes = map[transport.ErrorCode]struct{}{
	transport.DeniedErrorCode:          {},
	transport.ManifestUnknownErrorCode: {},
	transport.NameUnknownErrorCode:     {},
	transport.UnauthorizedErrorCode:    {},
}

type fetchManager struct {
	puller *remote.Puller
}

func newManager() (*fetchManager, error) {
	puller, err := remote.NewPuller(
		remote.WithPlatform(v1.Platform{
			Architecture: constants.ArchAmd64,
			OS:           "linux",
		}),
		remote.WithAuthFromKeychain(authn.DefaultKeychain),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create puller: %w", err)
	}

	return &fetchManager{
		puller: puller,
	}, nil
}

// CheckReleaseExists fails when the repository has no manifest for the tag,
// which is how a release that was never published shows itself. It reads the
// manifest head only, so it downloads nothing.
func CheckReleaseExists(ctx context.Context, repository, tag string) error {
	repoRef, err := name.NewTag(repository + ":" + tag)
	if err != nil {
		return fmt.Errorf("failed to parse image reference %s:%s: %w", repository, tag, err)
	}

	m, err := newManager()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, releaseCheckTimeout)
	defer cancel()

	if _, err = m.puller.Head(ctx, repoRef); err != nil {
		return releaseError(err, repoRef)
	}

	return nil
}

// releaseError says which release is missing when the registry answers that the
// manifest is absent or unreadable, and keeps the registry error otherwise.
func releaseError(err error, ref name.Tag) error {
	var transportErr *transport.Error

	if errors.As(err, &transportErr) && manifestMissing(transportErr) {
		return fmt.Errorf("HeimdallOS has not released %s: the manifest of %s is not published: %w", ref.TagStr(), ref, err)
	}

	return fmt.Errorf("failed to check %s: %w", ref, err)
}

// manifestMissing reports whether the registry error means the manifest does
// not exist, or the caller may not see it.
func manifestMissing(err *transport.Error) bool {
	switch err.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}

	for _, diagnostic := range err.Errors {
		if _, ok := notReleasedErrorCodes[diagnostic.Code]; ok {
			return true
		}
	}

	return false
}

func (m *fetchManager) fetchImageByTag(ctx context.Context, repository, tag string, imageHandler imageHandler) error {
	// set a timeout for fetching, but don't bind it to any context, as we want fetch operation to finish
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()

	// light check first - if the image exists, and resolve the digest
	// it's important to do further checks by digest exactly
	repoRef, err := name.NewTag(repository + ":" + tag)
	if err != nil {
		return fmt.Errorf("failed to parse image reference: %w", err)
	}

	descriptor, err := m.puller.Head(ctx, repoRef)
	if err != nil {
		return err
	}

	digestRef := repoRef.Digest(descriptor.Digest.String())

	return m.fetchImageByDigest(ctx, digestRef, imageHandler)
}

// fetchImageByDigest fetches an image by digest, verifies signatures, and exports it to the storage.
func (m *fetchManager) fetchImageByDigest(ctx context.Context, digestRef name.Digest, imageHandler imageHandler) error {
	var err error

	// set a timeout for fetching, but don't bind it to any context, as we want fetch operation to finish
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()

	desc, err := m.puller.Get(ctx, digestRef)
	if err != nil {
		return fmt.Errorf("error pulling image %s: %w", digestRef, err)
	}

	img, err := desc.Image()
	if err != nil {
		return fmt.Errorf("error creating image from descriptor: %w", err)
	}

	return imageHandler(ctx, img)
}

// imageExportHandler exports the image for further processing.
func imageExportHandler(exportHandler func(r io.Reader) error) imageHandler {
	return func(_ context.Context, img v1.Image) error {
		r, w := io.Pipe()

		var eg errgroup.Group

		eg.Go(func() error {
			defer w.Close() //nolint:errcheck

			return crane.Export(img, w)
		})

		eg.Go(func() error {
			err := exportHandler(r)
			if err != nil {
				r.CloseWithError(err) // signal the exporter to stop
			}

			return err
		})

		if err := eg.Wait(); err != nil {
			return fmt.Errorf("error extracting the image: %w", err)
		}

		return nil
	}
}
