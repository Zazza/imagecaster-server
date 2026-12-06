package sdcpp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "image/jpeg"

	xdraw "golang.org/x/image/draw"

	"imagecaster-server/imgb64"
)

func (f *Facade) checkpoints(w http.ResponseWriter) {
	out := []map[string]string{}
	seen := map[string]bool{}
	if f.cfg.ModelsDir != "" {
		filepath.WalkDir(f.cfg.ModelsDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !hasModelExt(d.Name()) {
				return nil
			}
			rel, rerr := filepath.Rel(f.cfg.ModelsDir, p)
			if rerr != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			seen[rel] = true
			seen[stem(rel)] = true
			out = append(out, map[string]string{"name": rel, "file": p})
			return nil
		})
	}
	keys := make([]string, 0, len(f.cfg.Aliases))
	for k := range f.cfg.Aliases {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if seen[k] || seen[stem(k)] {
			continue
		}
		out = append(out, map[string]string{"name": k, "file": ""})
	}
	respondJSON(w, http.StatusOK, map[string]any{"checkpoints": out})
}

func (f *Facade) vaes(w http.ResponseWriter) {
	out := []map[string]string{}
	if f.cfg.VAEDir != "" {
		if ents, err := os.ReadDir(f.cfg.VAEDir); err == nil {
			for _, e := range ents {
				if e.IsDir() || !hasModelExt(e.Name()) {
					continue
				}
				out = append(out, map[string]string{"name": e.Name(), "file": filepath.Join(f.cfg.VAEDir, e.Name())})
			}
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"vaes": out})
}

func (f *Facade) loras(w http.ResponseWriter, r *http.Request) {
	list, err := f.fetchLoras(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"loras": list})
}

func (f *Facade) upscalers(w http.ResponseWriter) {
	out := []map[string]any{
		{"name": "lanczos", "scale": 4},
		{"name": "nearest", "scale": 4},
	}
	for _, p := range f.upscalerFiles() {
		out = append(out, map[string]any{"name": strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)), "scale": 4})
	}
	respondJSON(w, http.StatusOK, map[string]any{"upscalers": out})
}

const (
	maxSide   = 16384
	maxPixels = 64_000_000
)

var imageLimits = imgb64.Limits{MaxSide: maxSide, MaxPixels: maxPixels}

func decodeImageB64(s string) (image.Image, error) {
	return imgb64.Decode(s, imageLimits)
}

func encodePNG(img image.Image) (string, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// flattenRGB returns nil for a picture decoded without an alpha channel,
// and an RGB copy with the alpha dropped (over white) otherwise — the DGL
// upscale() refuses a picture that carries an alpha channel, opaque or not
// («upscale requires RGB»); the removed route took them. Go's PNG decoder
// hands an alpha-channel PNG back as NRGBA (also paletted with tRNS, as
// NRGBA or RGBA), a plain RGB PNG as RGBA with every alpha 255.
func flattenRGB(img image.Image) image.Image {
	switch im := img.(type) {
	case *image.NRGBA:
		return compositeOverWhite(img)
	case *image.RGBA:
		for i := 3; i < len(im.Pix); i += 4 {
			if im.Pix[i] != 0xff {
				return compositeOverWhite(img)
			}
		}
		return nil
	case *image.Gray, *image.YCbCr, *image.CMYK:
		return nil
	}
	if o, ok := img.(interface{ Opaque() bool }); !ok || !o.Opaque() {
		return compositeOverWhite(img)
	}
	return nil
}

func compositeOverWhite(img image.Image) image.Image {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	xdraw.Draw(dst, dst.Bounds(), image.White, image.Point{}, xdraw.Src)
	xdraw.Draw(dst, dst.Bounds(), img, b.Min, xdraw.Over)
	return dst
}

func resizeTo(img image.Image, w, h int, k xdraw.Interpolator) image.Image {
	b := img.Bounds()
	if b.Dx() == w && b.Dy() == h {
		return img
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	k.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
	return dst
}

func upscaleTarget(w, h int, scale float64) (int, int, error) {
	fw, fh := math.Round(float64(w)*scale), math.Round(float64(h)*scale)
	if !(fw >= 1 && fh >= 1 && fw <= maxSide && fh <= maxSide && fw*fh <= maxPixels) {
		return 0, 0, apiErr(http.StatusBadRequest, "invalid_params", "bad scale %v: result must be 1..%d px per side and at most %d MP", scale, maxSide, maxPixels/1_000_000)
	}
	return int(fw), int(fh), nil
}

func upscaleScale(p GenParams) float64 {
	if p.Scale != nil && *p.Scale > 0 {
		return *p.Scale
	}
	return 2
}

func (f *Facade) checkUpscale(p GenParams) error {
	if p.Image == "" {
		return apiErr(http.StatusBadRequest, "invalid_params", "upscale needs params.image")
	}
	w, h, err := imgb64.Check(p.Image, imageLimits)
	if err != nil {
		return apiErr(http.StatusBadRequest, "invalid_params", "decode image: %v", err)
	}
	if _, _, err := upscaleTarget(w, h, upscaleScale(p)); err != nil {
		return err
	}
	_, err = f.resolveUpscaler(p.Upscaler, false)
	return err
}

func (f *Facade) upscale(ctx context.Context, p GenParams) ([]string, map[string]any, error) {
	src, err := decodeImageB64(p.Image)
	if err != nil {
		return nil, nil, apiErr(http.StatusBadRequest, "invalid_params", "decode image: %v", err)
	}
	scale := upscaleScale(p)
	tw, th, err := upscaleTarget(src.Bounds().Dx(), src.Bounds().Dy(), scale)
	if err != nil {
		return nil, nil, err
	}
	name, err := f.resolveUpscaler(p.Upscaler, false)
	if err != nil {
		return nil, nil, err
	}
	var out image.Image
	switch name {
	case "Nearest":
		out = resizeTo(src, tw, th, xdraw.NearestNeighbor)
	case "Lanczos":
		out = resizeTo(src, tw, th, xdraw.CatmullRom)
	default:
		up, err := f.upscaleByModel(ctx, p, name, scale)
		if err != nil {
			return nil, nil, err
		}
		out = resizeTo(up, tw, th, xdraw.CatmullRom)
	}
	enc, err := encodePNG(out)
	if err != nil {
		return nil, nil, apiErr(http.StatusInternalServerError, "sd_failed", "encode png: %v", err)
	}
	info := map[string]any{"upscaler": p.Upscaler, "scale": scale, "width": tw, "height": th, "backend": "sd.cpp"}
	return []string{enc}, info, nil
}

// dglUpscaleSource is the whole model-backed upscale as a DGL script: the
// upscaler path is spliced in as a literal (sd.cpp accepts resource
// arguments as literals only), the picture comes as the named input.
const dglUpscaleSource = `# version: 0.0.0
fn main(image_data) {
    upscaler = load_upscaler(%s)
    pixels = image::decode(image_data)
    output = upscale(upscaler, image::to_u8(pixels))
    return {result = image::encode(output, format = "png")}
}
`

// upscaleByModel runs a model-backed upscaler on the picture and returns the
// decoded result at the upscaler's own factor (x4, twice when more is
// asked). sd.cpp removed POST /sdcpp/v1/upscale together with the unload
// route (#2404): from then on the only way is a DGL script, with the
// picture passed as a named input (#2508). The route is probed once; after
// a 404 every upscale goes to DGL directly.
func (f *Facade) upscaleByModel(ctx context.Context, p GenParams, name string, scale float64) (image.Image, error) {
	repeats := 1
	if scale > 4 {
		repeats = 2
	}
	if f.cfg.UpscaleByDGL {
		return f.upscaleDGL(ctx, p.Image, name, repeats)
	}
	code, body, err := f.do(ctx, http.MethodPost, "/sdcpp/v1/upscale", map[string]any{"image": p.Image, "upscaler": name, "repeats": repeats}, 10*time.Minute)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, apiErr(http.StatusBadGateway, "sd_failed", "sd-server unavailable: %v", err)
	}
	if code == http.StatusNotFound {
		f.cfg.UpscaleByDGL = true
		return f.upscaleDGL(ctx, p.Image, name, repeats)
	}
	if code != http.StatusOK {
		return nil, submitError(code, body)
	}
	var resp struct {
		Images []struct {
			B64 string `json:"b64_json"`
		} `json:"images"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || len(resp.Images) == 0 {
		return nil, apiErr(http.StatusBadGateway, "sd_failed", "sd-server upscale: bad response: %s", truncate(body, 200))
	}
	return decodeImageB64(resp.Images[0].B64)
}

// upscaleDGL is the fallback for sd.cpp without the upscale route: the same
// load_upscaler + upscale the route ran, as a DGL script; a second pass
// feeds the first result back, as «repeats» did. An sd.cpp older than
// #2508 takes no named inputs and answers 400 — that is reported as it is,
// the engine has to be updated.
func (f *Facade) upscaleDGL(ctx context.Context, image, name string, repeats int) (image.Image, error) {
	var path string
	for _, u := range f.upscalerFiles() {
		base := filepath.Base(u)
		if strings.TrimSuffix(base, filepath.Ext(base)) == name {
			path = u
			break
		}
	}
	if path == "" {
		return nil, apiErr(http.StatusBadRequest, "invalid_params", "upscaler %q is not available on this server", name)
	}
	// The DGL upscale() takes RGB only, and a picture with an alpha channel
	// or a palette (a screenshot, a PNG with transparency) is refused with
	// «upscale requires RGB» — the removed route accepted them. The first
	// pass gets the picture flattened to RGB by the server itself.
	src, err := decodeImageB64(image)
	if err != nil {
		return nil, apiErr(http.StatusBadRequest, "invalid_params", "decode image: %v", err)
	}
	if opaque := flattenRGB(src); opaque != nil {
		image, err = encodePNG(opaque)
		if err != nil {
			return nil, apiErr(http.StatusInternalServerError, "sd_failed", "encode png: %v", err)
		}
	}
	for range repeats {
		b64, err := f.runDGL(ctx, fmt.Sprintf(dglUpscaleSource, strconv.Quote(path)), map[string]dglInput{
			"image_data": {Type: "bytes", Value: image},
		})
		if err != nil {
			var ae *apiError
			if ctx.Err() == nil && errors.As(err, &ae) && ae.code == "sd_failed" && strings.Contains(ae.msg, "HTTP 400") {
				return nil, apiErr(http.StatusBadGateway, "sd_failed", "sd.cpp has neither the upscale route nor named DGL inputs, update the engine: %s", ae.msg)
			}
			return nil, err
		}
		image = b64
	}
	return decodeImageB64(image)
}
