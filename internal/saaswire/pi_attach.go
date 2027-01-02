package saaswire

import (
	"regexp"
	"slices"
)

// Attachments travel to the device in fixed chunks. Every action is idempotent
// on an identifier the browser chooses, so none of them needs a request_id and
// none takes room in the device's result cache.
const (
	PiChunk          = 128 << 10
	PiMaxOriginal    = 25 << 20
	PiMaxView        = 3584 << 10
	PiMaxThumb       = 48 << 10
	PiMaxText        = 25 << 20
	PiMaxPages       = 500
	PiMaxPageParts   = 20
	PiMaxAttachments = 10
	// PiAttachBody is the request limit of the upload endpoint: one chunk in
	// base64 plus its envelope.
	PiAttachBody = 192 << 10
)

// Part roles.
const (
	PiOriginal = "original"
	PiView     = "view"
	PiThumb    = "thumb"
	PiText     = "text"
	PiPage     = "page"
)

var (
	piAttachmentID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	piDigest       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	piMIME         = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,63}/[a-z0-9][a-z0-9.+-]{0,90}$`)
)

// PiImageType reports a format every supported provider accepts.
func PiImageType(mime string) bool {
	return mime == "image/png" || mime == "image/jpeg" || mime == "image/webp"
}

type PiPart struct {
	Role   string `json:"role"`
	Type   string `json:"type"`
	Size   int    `json:"size"`
	SHA256 string `json:"sha256"`
	Page   int    `json:"page,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type PiAttachBegin struct {
	AttachmentID string   `json:"attachment_id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Size         int      `json:"size"`
	Parts        []PiPart `json:"parts"`
}

type PiAttachChunk struct {
	AttachmentID string `json:"attachment_id"`
	Part         int    `json:"part"`
	Index        int    `json:"index"`
	Data         []byte `json:"data"`
}

type PiAttachDiscard struct {
	AttachmentID string `json:"attachment_id"`
}

type PiAttachRead struct {
	AttachmentID string `json:"attachment_id"`
	Part         int    `json:"part"`
	Index        int    `json:"index"`
}

// PiVision records the owner's word on whether a model reads images. A null
// vision goes back to what the model catalog says.
type PiVision struct {
	ProfileID string `json:"profile_id"`
	Model     string `json:"model"`
	Vision    *bool  `json:"vision"`
}

// PiAttachAction reports the actions of the upload endpoint.
func PiAttachAction(action string) bool {
	switch action {
	case "pi.attach.begin", "pi.attach.chunk", "pi.attach.discard", "pi.attach.read":
		return true
	}
	return false
}

func (p PiPart) valid(kind string) bool {
	if p.Size <= 0 || !piDigest.MatchString(p.SHA256) || !piMIME.MatchString(p.Type) ||
		p.Width < 0 || p.Height < 0 || p.Width > 1<<16 || p.Height > 1<<16 || (p.Role == PiPage) != (p.Page != 0) {
		return false
	}
	switch p.Role {
	case PiOriginal:
		return p.Size <= PiMaxOriginal
	case PiView:
		return kind == "image" && p.Size <= PiMaxView && PiImageType(p.Type)
	case PiThumb:
		return p.Size <= PiMaxThumb && p.Type == "image/jpeg"
	case PiText:
		return (kind == "text" || kind == "pdf") && p.Size <= PiMaxText && p.Type == "text/plain"
	case PiPage:
		return kind == "pdf" && p.Page > 0 && p.Page <= PiMaxPages && p.Size <= PiMaxView && PiImageType(p.Type)
	}
	return false
}

func (p PiAttachBegin) valid() bool {
	if !piAttachmentID.MatchString(p.AttachmentID) || !PiTitleValid(p.Name) ||
		!slices.Contains([]string{"image", "text", "pdf", "file"}, p.Kind) ||
		len(p.Parts) == 0 || len(p.Parts) > 4+PiMaxPageParts {
		return false
	}
	roles, pages, original, view := map[string]bool{}, map[int]bool{}, PiPart{}, false
	for _, part := range p.Parts {
		if !part.valid(p.Kind) {
			return false
		}
		if part.Role == PiPage {
			if pages[part.Page] || len(pages) == PiMaxPageParts {
				return false
			}
			pages[part.Page] = true
			continue
		}
		if roles[part.Role] {
			return false
		}
		roles[part.Role] = true
		switch part.Role {
		case PiOriginal:
			original = part
		case PiView:
			view = true
		}
	}
	// An image needs something to show the model.
	if p.Kind == "image" && !view && !(PiImageType(original.Type) && original.Size <= PiMaxView) {
		return false
	}
	return roles[PiOriginal] && original.Size == p.Size
}

func parsePiAttach(cmd Command) any {
	switch cmd.Action {
	case "pi.attach.begin":
		var p PiAttachBegin
		if Decode(cmd.Input, &p) && p.valid() {
			return p
		}
	case "pi.attach.chunk":
		var p PiAttachChunk
		if Decode(cmd.Input, &p) && piAttachmentID.MatchString(p.AttachmentID) && p.Part >= 0 && p.Part < 4+PiMaxPageParts &&
			p.Index >= 0 && p.Index < PiMaxOriginal/PiChunk && len(p.Data) > 0 && len(p.Data) <= PiChunk {
			return p
		}
	case "pi.attach.discard":
		var p PiAttachDiscard
		if Decode(cmd.Input, &p) && piAttachmentID.MatchString(p.AttachmentID) {
			return p
		}
	case "pi.attach.read":
		var p PiAttachRead
		if Decode(cmd.Input, &p) && piAttachmentID.MatchString(p.AttachmentID) && p.Part >= 0 && p.Part < 4+PiMaxPageParts &&
			p.Index >= 0 && p.Index < PiMaxOriginal/PiChunk {
			return p
		}
	case "pi.vision":
		var p PiVision
		if Decode(cmd.Input, &p) && piID.MatchString(p.ProfileID) && PiModelValid(p.Model) {
			return p
		}
	}
	return nil
}
