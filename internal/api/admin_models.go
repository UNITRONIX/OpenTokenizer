package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/catalog"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

const customModelWriteTimeout = 5 * time.Second

func decodeModelSpec(w http.ResponseWriter, r *http.Request, spec *config.ModelConfig) bool {
	body := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := json.NewDecoder(body).Decode(spec); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body",
			"invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func writeModelError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, catalog.ErrModelExists):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "model_exists", err.Error())
	case errors.Is(err, catalog.ErrModelNotFound):
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "model_not_found", err.Error())
	case errors.Is(err, catalog.ErrNotCustom):
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "not_custom_model", err.Error())
	case errors.Is(err, catalog.ErrModelInUse):
		writeAPIError(w, http.StatusConflict, "invalid_request_error", "model_in_use", err.Error())
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_model", err.Error())
	}
}

func (s *Server) handleCreateModel(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	var spec config.ModelConfig
	if !decodeModelSpec(w, r, &spec) {
		return
	}
	resolved, err := s.cat.CreateCustom(spec)
	if err != nil {
		writeModelError(w, err)
		return
	}
	payload, err := json.Marshal(spec)
	if err != nil {
		_ = s.cat.DeleteCustom(spec.ID)
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_model",
			"could not encode the model spec: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	if _, err := s.store.CreateCustomModel(ctx, spec.ID, spec.BasedOn, string(payload)); err != nil {
		_ = s.cat.DeleteCustom(spec.ID)
		s.logger.Error("persist custom model failed", "id", spec.ID, "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not persist the custom model")
		return
	}
	writeJSON(w, http.StatusCreated, s.catalogInfo(resolved, s.mcpSnapshot(r.Context())))
}

func (s *Server) handleUpdateModel(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id := r.PathValue("id")
	var spec config.ModelConfig
	if !decodeModelSpec(w, r, &spec) {
		return
	}
	if spec.ID != "" && spec.ID != id {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request",
			fmt.Sprintf("id in the body (%q) does not match the path (%q)", spec.ID, id))
		return
	}
	spec.ID = id

	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()
	var previous []byte
	if rec, err := s.store.GetCustomModel(ctx, id); err != nil {
		s.logger.Error("load custom model failed", "id", id, "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not load the custom model")
		return
	} else if rec != nil {
		previous = []byte(rec.Spec)
	}

	resolved, err := s.cat.UpdateCustom(id, spec)
	if err != nil {
		writeModelError(w, err)
		return
	}
	payload, err := json.Marshal(spec)
	if err != nil {
		s.restoreCustomModel(id, previous)
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_model",
			"could not encode the model spec: "+err.Error())
		return
	}
	ok, err := s.store.UpdateCustomModel(ctx, id, spec.BasedOn, string(payload))
	if err != nil || !ok {
		s.restoreCustomModel(id, previous)
		if err == nil {
			err = fmt.Errorf("custom model %q is missing from the database", id)
		}
		s.logger.Error("persist custom model update failed", "id", id, "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not persist the custom model")
		return
	}
	writeJSON(w, http.StatusOK, s.catalogInfo(resolved, s.mcpSnapshot(r.Context())))
}

func (s *Server) handleDeleteModel(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), customModelWriteTimeout)
	defer cancel()

	rec, err := s.store.GetCustomModel(ctx, id)
	if err != nil {
		s.logger.Error("load custom model failed", "id", id, "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not load the custom model")
		return
	}
	if err := s.cat.DeleteCustom(id); err != nil {
		writeModelError(w, err)
		return
	}
	if rec == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if _, err := s.store.DeleteCustomModel(ctx, id); err != nil {
		s.restoreStoredCustomModel(rec)
		s.logger.Error("persist custom model delete failed", "id", id, "err", err)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "internal_error",
			"could not delete the custom model")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// restoreCustomModel puts a previously stored spec back into the in-memory
// catalog after a failed write.
func (s *Server) restoreCustomModel(id string, previous []byte) {
	if len(previous) == 0 {
		return
	}
	var spec config.ModelConfig
	if err := json.Unmarshal(previous, &spec); err != nil {
		return
	}
	spec.ID = id
	_, _ = s.cat.UpdateCustom(id, spec)
}

func (s *Server) restoreStoredCustomModel(rec *store.CustomModel) {
	var spec config.ModelConfig
	if err := json.Unmarshal([]byte(rec.Spec), &spec); err != nil {
		return
	}
	spec.ID = rec.ID
	spec.BasedOn = rec.Base
	_, _ = s.cat.CreateCustom(spec)
}
