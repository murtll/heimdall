// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package imager

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
	"github.com/siderolabs/gen/xerrors"
	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"

	"github.com/siderolabs/talos/pkg/imager/profile"
	"github.com/siderolabs/talos/pkg/machinery/version"
)

// recipeFlags are the flags that build from an image recipe.
var recipeFlags struct {
	path    string
	catalog string
}

// customizationFlags describe the same things as a recipe. They cannot be
// combined with --recipe, because the recipe ID would then not describe
// the image.
var customizationFlags = []string{
	"system-extension-image", "extra-kernel-arg", "meta", "overlay-name", "overlay-image", "overlay-option",
}

// recipeCmd groups the commands that work with recipes without building.
var recipeCmd = &cobra.Command{
	Use:   "recipe",
	Short: "Work with image recipes",
}

var recipeIDCmd = &cobra.Command{
	Use:   "id <recipe.yaml>",
	Short: "Print the ID of an image recipe without building anything",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		r, err := readRecipe(args[0])
		if err != nil {
			return err
		}

		fmt.Fprintln(cmd.OutOrStdout(), r.ID())

		return nil
	},
}

// recipeCatalogOptions select the entries that `imager recipe catalog` prints.
type recipeCatalogOptions struct {
	version string
	kind    string
	format  string
}

// recipeCatalogFlags hold the values of the flags of the recipe catalog command.
var recipeCatalogFlags recipeCatalogOptions

// catalogImage is one entry of the exported catalog: the name a recipe uses and
// the image that the catalog pins for the requested version.
type catalogImage struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

// catalogExport is the output of `imager recipe catalog`.
type catalogExport struct {
	Extensions []catalogImage `json:"extensions"`
	Overlays   []catalogImage `json:"overlays"`
}

// recipeCatalogCmd prints the images of the catalog for a version, so that a
// release can name them before anything carries them.
var recipeCatalogCmd = &cobra.Command{
	Use:   "catalog",
	Short: "Print the images the catalog resolves to for a version",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return printCatalog(cmd)
	},
}

func init() {
	rootCmd.PersistentFlags().StringVar(&recipeFlags.path, "recipe", "",
		"Build from an image recipe: extensions by name, kernel arguments, overlay and META values. Cannot be combined with "+
			"--system-extension-image, --extra-kernel-arg, --meta and the overlay flags")
	rootCmd.PersistentFlags().StringVar(&recipeFlags.catalog, "extensions-catalog", "",
		"Resolve the extensions of --recipe with this catalog instead of the one built into the imager")

	recipeCatalogCmd.Flags().StringVar(&recipeCatalogFlags.version, "version", version.Tag,
		"HeimdallOS version to resolve the catalog for, for example v1.15.0")
	recipeCatalogCmd.Flags().StringVar(&recipeCatalogFlags.kind, "kind", "all",
		"Entries to print: all, extension or overlay")
	recipeCatalogCmd.Flags().StringVar(&recipeCatalogFlags.format, "format", "refs",
		"Output format: refs prints one pinned image reference per line, json prints the names with their images")

	recipeCmd.AddCommand(recipeIDCmd, recipeCatalogCmd)
	rootCmd.AddCommand(recipeCmd)
}

// printCatalog writes the entries of the catalog that cover the requested
// version in the requested format.
func printCatalog(cmd *cobra.Command) error {
	if recipeCatalogFlags.format != "refs" && recipeCatalogFlags.format != "json" {
		return xerrors.NewTaggedf[profile.InvalidInputTag]("format %q must be refs or json", recipeCatalogFlags.format)
	}

	export, err := exportCatalog(recipeCatalogFlags)
	if err != nil {
		return err
	}

	if recipeCatalogFlags.format == "refs" {
		return printCatalogRefs(cmd, export)
	}

	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")

	if err := encoder.Encode(export); err != nil {
		return fmt.Errorf("writing the catalog: %w", err)
	}

	return nil
}

// printCatalogRefs writes one pinned image reference per line, in the order of
// the catalog and without repeats.
func printCatalogRefs(cmd *cobra.Command, export *catalogExport) error {
	seen := map[string]bool{}

	for _, images := range [][]catalogImage{export.Extensions, export.Overlays} {
		for _, image := range images {
			if seen[image.Image] {
				continue
			}

			seen[image.Image] = true

			if _, err := fmt.Fprintln(cmd.OutOrStdout(), image.Image); err != nil {
				return fmt.Errorf("writing the catalog: %w", err)
			}
		}
	}

	return nil
}

// exportCatalog resolves every entry of the catalog for the requested version.
// An entry without an image for that version is left out: the catalog carries
// images from a version on, and an older version has none of them.
func exportCatalog(flags recipeCatalogOptions) (*catalogExport, error) {
	if !semver.IsValid(flags.version) {
		return nil, xerrors.NewTaggedf[profile.InvalidInputTag]("version %q is not a semantic version with a v prefix, such as v1.15.0", flags.version)
	}

	if flags.kind != "all" && flags.kind != "extension" && flags.kind != "overlay" {
		return nil, xerrors.NewTaggedf[profile.InvalidInputTag]("kind %q must be all, extension or overlay", flags.kind)
	}

	c, err := loadCatalog(recipeFlags.catalog)
	if err != nil {
		return nil, err
	}

	export := &catalogExport{
		Extensions: []catalogImage{},
		Overlays:   []catalogImage{},
	}

	if flags.kind != "overlay" {
		export.Extensions = imagesForVersion(c.Extensions, flags.version)
	}

	if flags.kind != "extension" {
		overlays := make([]catalog.Entry, 0, len(c.Overlays))

		for _, overlay := range c.Overlays {
			overlays = append(overlays, overlay.Entry)
		}

		export.Overlays = imagesForVersion(overlays, flags.version)
	}

	return export, nil
}

// imagesForVersion returns the name and the image of every entry that covers
// the version, in the order of the catalog.
func imagesForVersion(entries []catalog.Entry, version string) []catalogImage {
	images := make([]catalogImage, 0, len(entries))

	for _, entry := range entries {
		if image := entryImage(entry, version); image != "" {
			images = append(images, catalogImage{Name: entry.Name, Image: image})
		}
	}

	return images
}

// entryImage returns the image of the entry for the version, or an empty string
// when none of its ranges covers it.
func entryImage(entry catalog.Entry, version string) string {
	for _, candidate := range entry.Images {
		if semver.Compare(version, candidate.Since) >= 0 && (candidate.Until == "" || semver.Compare(version, candidate.Until) < 0) {
			return candidate.Image
		}
	}

	return ""
}

// applyRecipe resolves the recipe given with --recipe for the version of
// this imager and the target architecture, and sets the customization
// flags from it, so the rest of the command builds the image as if the
// user had typed them. It prints the recipe ID first.
func applyRecipe(cmd *cobra.Command, baseProfile string) error {
	if recipeFlags.path == "" {
		return nil
	}

	if baseProfile == "-" {
		return xerrors.NewTaggedf[profile.InvalidInputTag]("--recipe needs a profile name such as iso or installer, not a profile on standard input")
	}

	for _, name := range customizationFlags {
		if cmd.Flags().Changed(name) {
			return xerrors.NewTaggedf[profile.InvalidInputTag]("--recipe cannot be combined with --%s: put the customization into the recipe", name)
		}
	}

	r, err := readRecipe(recipeFlags.path)
	if err != nil {
		return err
	}

	cat, err := loadCatalog(recipeFlags.catalog)
	if err != nil {
		return err
	}

	plan, err := cat.Resolve(r, version.Tag, cmdFlags.Arch)
	if err != nil {
		return xerrors.NewTaggedf[profile.InvalidInputTag]("recipe %s: %w", recipeFlags.path, err)
	}

	fmt.Fprintf(os.Stderr, "recipe ID: %s\ninstaller tag for this recipe and version: installer:%s-%s\n", r.ID(), r.ID(), version.Tag)

	return setCustomizationFlags(cmd, plan)
}

// setCustomizationFlags sets the flags through cobra, so that they are
// parsed and validated exactly like flags typed by the user.
func setCustomizationFlags(cmd *cobra.Command, plan *catalog.Plan) error {
	for _, arg := range plan.ImagerArgs() {
		name, value, _ := strings.Cut(strings.TrimPrefix(arg, "--"), "=")

		if err := cmd.Flags().Set(name, value); err != nil {
			return xerrors.NewTaggedf[profile.InvalidInputTag]("setting --%s from the recipe: %w", name, err)
		}
	}

	return nil
}

func readRecipe(path string) (*recipe.Recipe, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, xerrors.NewTaggedf[profile.InvalidInputTag]("reading recipe: %w", err)
	}

	r, err := recipe.Parse(data)
	if err != nil {
		return nil, xerrors.NewTaggedf[profile.InvalidInputTag]("recipe %s: %w", path, err)
	}

	return r, nil
}

func loadCatalog(path string) (*catalog.Catalog, error) {
	if path == "" {
		c, err := catalog.Default()
		if err != nil {
			return nil, fmt.Errorf("loading the built-in extensions catalog: %w", err)
		}

		return c, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, xerrors.NewTaggedf[profile.InvalidInputTag]("reading extensions catalog: %w", err)
	}

	c, err := catalog.Load(data)
	if err != nil {
		return nil, xerrors.NewTaggedf[profile.InvalidInputTag]("extensions catalog %s: %w", path, err)
	}

	return c, nil
}
