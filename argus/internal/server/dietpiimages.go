// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 g-guglielmi

package server

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// dietpiImage is one DietPi image the DietPi method of Add probe links (DESIGN 14a): DietPi's own
// download from dietpi.com, never a copy of ours. Its size and build date come from the download
// server (a HEAD request, with the GitHub lookups): DietPi's image names carry no version.
type dietpiImage struct {
	ID    string `json:"id"`    // "rpi234", "rpi5", "neo3", "neo3plus", "pc"
	Label string `json:"label"` // what it is for
	Name  string `json:"name"`  // the file name
	URL   string `json:"url"`
	Size  int64  `json:"size,omitempty"` // bytes, 0 when unknown
	Date  int64  `json:"date,omitempty"` // when it was built (Last-Modified, unix seconds), 0 when unknown

	// pending: DietPi has announced no image for this board yet. It is offered only once the download
	// server has it, so the board turns up in the wizard by itself the day DietPi publishes it.
	pending bool
}

const dietpiImageURL = "https://dietpi.com/downloads/images/"

// dietpiImages are the images the wizard offers, Debian 13 based: a 64-bit Raspberry Pi or NanoPi
// (the probe image is arm64) and an x86-64 mini PC with UEFI (written by the Argus probe installer
// stick).
var dietpiImages = []dietpiImage{
	{ID: "rpi234", Label: "Raspberry Pi 3, 4 or Zero 2 W", Name: "DietPi_RPi234-ARMv8-Trixie.img.xz",
		URL: dietpiImageURL + "DietPi_RPi234-ARMv8-Trixie.img.xz"},
	{ID: "rpi5", Label: "Raspberry Pi 5", Name: "DietPi_RPi5-ARMv8-Trixie.img.xz",
		URL: dietpiImageURL + "DietPi_RPi5-ARMv8-Trixie.img.xz"},
	{ID: "neo3", Label: "NanoPi NEO3", Name: "DietPi_NanoPiNEO3-ARMv8-Trixie.img.xz",
		URL: dietpiImageURL + "DietPi_NanoPiNEO3-ARMv8-Trixie.img.xz"},
	// DietPi has no NEO3 Plus image yet (MichaIng/DietPi discussion 8390). Its NanoPi Zero2 image ran
	// the board until DietPi moved it to the mainline kernel (2026-11-21), whose Zero2 device tree
	// does not start a NEO3 Plus (seen on a real board). So the board waits for its own image.
	{ID: "neo3plus", Label: "NanoPi NEO3 Plus", Name: "DietPi_NanoPiNEO3Plus-ARMv8-Trixie.img.xz",
		URL: dietpiImageURL + "DietPi_NanoPiNEO3Plus-ARMv8-Trixie.img.xz", pending: true},
	{ID: "pc", Label: "Mini PC (x86-64, UEFI)", Name: "DietPi_NativePC-UEFI-x86_64-Trixie.img.xz",
		URL: dietpiImageURL + "DietPi_NativePC-UEFI-x86_64-Trixie.img.xz"},
}

// headDietPiImages asks the download server about each image at once. One it can't reach keeps its
// name and link, without size or date: the wizard then shows just those. A pending one is left out
// unless the server has it: a board is never offered an image that may not be there.
func headDietPiImages(ctx context.Context, imgs []dietpiImage) []dietpiImage {
	out := append([]dietpiImage(nil), imgs...)
	found := make([]bool, len(out))
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if size, date, ok := headImage(ctx, out[i].URL); ok {
				out[i].Size, out[i].Date, found[i] = size, date, true
			}
		}()
	}
	wg.Wait()
	kept := out[:0]
	for i, img := range out {
		if !img.pending || found[i] {
			kept = append(kept, img)
		}
	}
	return kept
}

// offeredDietPiImages is the list before the first lookup: the images that need none.
func offeredDietPiImages(imgs []dietpiImage) []dietpiImage {
	out := []dietpiImage{}
	for _, img := range imgs {
		if !img.pending {
			out = append(out, img)
		}
	}
	return out
}

// headImage is one HEAD to the download server: the size and Last-Modified of a file it has.
func headImage(ctx context.Context, url string) (size, date int64, ok bool) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodHead, url, nil)
	if err != nil {
		return 0, 0, false
	}
	req.Header.Set("User-Agent", "argus")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, false
	}
	if resp.ContentLength > 0 {
		size = resp.ContentLength
	}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		date = t.Unix()
	}
	return size, date, true
}
