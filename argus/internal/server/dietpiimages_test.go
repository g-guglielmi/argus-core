// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 g-guglielmi

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The download server's size and Last-Modified land on each image; one it can't answer for keeps
// its name and link only; a board DietPi has no image for yet turns up once the server has it.
func TestHeadDietPiImages(t *testing.T) {
	published := map[string]bool{"/a.img.xz": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method %s, want HEAD", r.Method)
		}
		if !published[r.URL.Path] {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Last-Modified", "Thu, 22 Oct 2026 15:21:23 GMT")
		w.Header().Set("Content-Length", "299179372")
	}))
	defer srv.Close()
	imgs := []dietpiImage{
		{ID: "pc", Name: "a.img.xz", URL: srv.URL + "/a.img.xz"},
		{ID: "gone", Name: "missing.img.xz", URL: srv.URL + "/missing.img.xz"},
		{ID: "neo3plus", Name: "neo3plus.img.xz", URL: srv.URL + "/neo3plus.img.xz", pending: true},
	}
	got := headDietPiImages(context.Background(), imgs)
	if len(got) != 2 {
		t.Fatalf("a pending board with no image on the server is not offered: %+v", got)
	}
	if got[0].Size != 299179372 || got[0].Date != 1792682483 {
		t.Fatalf("pc: %+v", got[0])
	}
	if got[1].ID != "gone" || got[1].Size != 0 || got[1].Date != 0 || got[1].URL == "" {
		t.Fatalf("a missing image: %+v", got[1])
	}

	published["/neo3plus.img.xz"] = true
	got = headDietPiImages(context.Background(), imgs)
	if len(got) != 3 || got[2].ID != "neo3plus" || got[2].Size == 0 {
		t.Fatalf("DietPi published the board's image, it is offered: %+v", got)
	}
	if len(imgs) != 3 || imgs[2].Size != 0 {
		t.Fatal("the list itself must not change")
	}
	for _, img := range offeredDietPiImages(dietpiImages) {
		if img.ID == "neo3plus" {
			t.Fatal("before the first lookup a pending board is not offered either")
		}
	}
	for _, img := range dietpiImages {
		if img.ID == "neo3plus" && (!img.pending || img.Name != "DietPi_NanoPiNEO3Plus-ARMv8-Trixie.img.xz") {
			t.Fatalf("the NEO3 Plus waits for DietPi's own image: %+v", img)
		}
	}
}
