package httpapi

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"

	"jad/backend-go/internal/webui"
)

// keepLiveImages decodes the inline images of a tool output the run just published, so the
// browser can show them before the result is in the transcript. The live message carries
// only their count; the image route of a stored message cannot find a result that is not
// persisted yet. The copies are dropped with the run's other state.
//
// part is the live message's part for item (StreamingRun.ProjectToolResult): the images are
// kept under the call id the browser will ask for, and the item is read once for all of them.
func (r *activeRun) keepLiveImages(item json.RawMessage, part webui.Part) {
	if part.InlineImages == 0 {
		return
	}
	decoded, ok := webui.InlineImages(item)
	if !ok || len(decoded) != part.InlineImages {
		return
	}
	images := make([]SessionImage, 0, len(decoded))
	var added int64
	for _, image := range decoded {
		images = append(images, SessionImage{ContentType: image.ContentType, Data: image.Data})
		added += liveImageBytes(image.ContentType, image.Data)
	}
	var limit int64
	if r.registry != nil {
		limit = r.registry.maxFinishedBytes
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A call's new images replace its old ones.
	r.dropLiveImagesLocked(part.CallID)
	if limit > 0 {
		// One call's images larger than the whole cap are not kept; the oldest calls'
		// images make room for the rest (server.run_state_max_bytes).
		if added > limit {
			return
		}
		for len(r.liveImageOrder) > 0 && r.liveImagesBytes+added > limit {
			r.dropLiveImagesLocked(r.liveImageOrder[0])
		}
	}
	if r.liveImages == nil {
		r.liveImages = make(map[string][]SessionImage)
	}
	r.liveImages[part.CallID] = images
	r.liveImagesBytes += added
	r.liveImageOrder = append(r.liveImageOrder, part.CallID)
}

// dropLiveImagesLocked forgets the images of one call. The caller holds r.mu.
func (r *activeRun) dropLiveImagesLocked(callID string) {
	images, ok := r.liveImages[callID]
	if !ok {
		return
	}
	for _, image := range images {
		r.liveImagesBytes -= liveImageBytes(image.ContentType, image.Data)
	}
	delete(r.liveImages, callID)
	if index := slices.Index(r.liveImageOrder, callID); index >= 0 {
		r.liveImageOrder = slices.Delete(r.liveImageOrder, index, index+1)
	}
}

// liveImageBytes is what one kept image counts against server.run_state_max_bytes.
func liveImageBytes(contentType string, data []byte) int64 {
	return int64(len(contentType) + len(data))
}

func (r *activeRun) liveImage(callID string, index int) (SessionImage, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	images := r.liveImages[callID]
	if index < 0 || index >= len(images) {
		return SessionImage{}, false
	}
	return images[index], true
}

// handleLiveRunImage serves an image of a tool result of the session's current run. Unlike
// the message image route it needs no transcript record, so it works while the run is going.
func (h *Handler) handleLiveRunImage(w http.ResponseWriter, r *http.Request, reference, profile, callID, position string) {
	index, err := strconv.Atoi(position)
	if err != nil || index < 0 || strconv.Itoa(index) != position {
		writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: "image position must be a non-negative integer"})
		return
	}
	resolved, err := h.resolve(r.Context(), reference, profile, "")
	if err != nil {
		writeJSONError(w, err)
		return
	}
	run := h.runs.current(h.runKey(resolved))
	if run == nil {
		writeJSONError(w, &StatusError{Code: http.StatusNotFound, Message: "image not found"})
		return
	}
	image, ok := run.liveImage(callID, index)
	if !ok {
		writeJSONError(w, &StatusError{Code: http.StatusNotFound, Message: "image not found"})
		return
	}
	writeImage(w, image, "private, no-store")
}
