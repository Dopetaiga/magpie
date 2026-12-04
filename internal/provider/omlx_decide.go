package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/yetone/magpie/internal/catalog"
)

// OMLXPreset is the oMLX preset's id.
const OMLXPreset = "omlx"

// oMLX (0.7.1.dev1, jundot/omlx#4315; #1641) serves decision models —
// Clef, Clef-Flash and OpenJev — at POST /v1/systemone, System One's
// questions and answers. Its /v1/models lists them among its chat models
// with nothing to tell them apart, under the alias the user gave one; its
// /v1/models/status, asked with the same key, says each model's
// model_type, "decision" for these (found by the checkpoint's files, so
// the folder's name needn't say it), beside the id and its alias. That list
// is the provider's decision models, as OpenRouter's is (listsDecisions),
// and a model it doesn't name stays a chat model.
func (p Provider) omlxDecides() bool {
	return p.Preset == OMLXPreset && p.Decide != "" && !p.DecideOnly()
}

// omlxDecisions is where an oMLX server says each model's type.
func omlxDecisions(base string) string {
	return strings.TrimRight(base, "/") + "/models/status"
}

// listedOMLXDecide are the decision models in oMLX's /v1/models/status,
// each by the name /v1/models gives it (its alias, if it has one) and with
// the window oMLX serves it with. One the user hid in oMLX is left out, as
// /v1/models leaves it out. Clef and OpenJev both read images.
func listedOMLXDecide(b []byte) ([]catalog.Model, error) {
	var out struct {
		Models *[]struct {
			ID               string `json:"id"`
			Alias            string `json:"model_alias"`
			ModelType        string `json:"model_type"`
			EngineType       string `json:"engine_type"`
			Hidden           bool   `json:"is_hidden"`
			MaxContextWindow int    `json:"max_context_window"`
			ContextLength    int    `json:"model_context_length"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Models == nil {
		return nil, fmt.Errorf("not oMLX's model status")
	}
	ms := []catalog.Model{}
	for _, m := range *out.Models {
		if m.ID == "" || m.Hidden || m.ModelType != "decision" && m.EngineType != "decision" {
			continue
		}
		id := m.ID
		if m.Alias != "" {
			id = m.Alias
		}
		images := true
		ctx := m.MaxContextWindow
		if ctx <= 0 {
			ctx = m.ContextLength
		}
		ms = append(ms, catalog.Model{ID: id, Name: id, Context: ctx, ImageInput: &images, Images: true})
	}
	return ms, nil
}

// omlxType is what oMLX's status says one model is, and the window it
// serves it with.
type omlxType struct {
	model   string
	engine  string
	context int
}

// readsImages says whether oMLX serves the model images: a vlm does, by
// its model_type or its engine_type, as a decision model is told by
// either (#8918).
func (t omlxType) readsImages() bool {
	return t.model == "vlm" || t.engine == "vlm"
}

// listedOMLXTypes is what oMLX's /v1/models/status says of every model,
// by the name /v1/models gives it (its alias, if it has one): what it
// says the model is, and the window it serves it with. One the user hid
// in oMLX names no chat model, as /v1/models leaves it out.
func listedOMLXTypes(b []byte) (map[string]omlxType, error) {
	var out struct {
		Models *[]struct {
			ID               string `json:"id"`
			Alias            string `json:"model_alias"`
			ModelType        string `json:"model_type"`
			EngineType       string `json:"engine_type"`
			MaxContextWindow int    `json:"max_context_window"`
			ContextLength    int    `json:"model_context_length"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Models == nil {
		return nil, fmt.Errorf("not oMLX's model status")
	}
	types := map[string]omlxType{}
	for _, m := range *out.Models {
		if m.ID == "" {
			continue
		}
		id := m.ID
		if m.Alias != "" {
			id = m.Alias
		}
		ctx := m.MaxContextWindow
		if ctx <= 0 {
			ctx = m.ContextLength
		}
		types[id] = omlxType{model: m.ModelType, engine: m.EngineType, context: ctx}
	}
	return types, nil
}

// withOMLXTypes gives the chat models of an oMLX server what its status
// says of them (#8918): a vlm reads images, as models.dev would say of
// one it knew, and the window it serves the model with fills one the
// chat list left unsaid (its max_model_len is one the list parser
// doesn't read). What the list or the user said is kept, and a status
// that can't be asked leaves the models as the list had them.
func (p Provider) withOMLXTypes(ctx context.Context, ms []catalog.Model) []catalog.Model {
	if !p.omlxDecides() || len(ms) == 0 {
		return ms
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, omlxDecisions(p.Decide), nil)
	if err != nil {
		return ms
	}
	if err := p.Sign(ctx, req, p.DecideProtocol(), nil); err != nil {
		return ms
	}
	res, err := Keyed(http.DefaultClient).Do(req)
	if err != nil {
		return ms
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return ms
	}
	types, err := listedOMLXTypes(b)
	if err != nil {
		return ms
	}
	out := append([]catalog.Model(nil), ms...)
	for i, m := range out {
		ty, ok := types[m.ID]
		if !ok {
			continue
		}
		if ty.readsImages() && out[i].ImageInput == nil {
			images := true
			out[i].ImageInput, out[i].Images = &images, true
		}
		if out[i].Context == 0 && ty.context > 0 {
			out[i].Context = ty.context
		}
	}
	return out
}
