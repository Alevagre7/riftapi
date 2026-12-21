package api

import (
	"net/http"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/store"
)

// registerIndexRoutes mounts the /index/* handlers.
func (s *Server) registerIndexRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /index/card-names", s.indexCardNames)
	mux.HandleFunc("GET /index/keywords", s.indexKeywords)

	mux.HandleFunc("GET /index/types", func(w http.ResponseWriter, r *http.Request) {
		s.indexStringField(w, r, store.CardFieldType, "types")
	})
	mux.HandleFunc("GET /index/supertypes", func(w http.ResponseWriter, r *http.Request) {
		s.indexStringField(w, r, store.CardFieldSupertype, "supertypes")
	})
	mux.HandleFunc("GET /index/domains", func(w http.ResponseWriter, r *http.Request) {
		s.indexArrayField(w, r, store.CardFieldDomains, "domains")
	})
	mux.HandleFunc("GET /index/rarities", func(w http.ResponseWriter, r *http.Request) {
		s.indexStringField(w, r, store.CardFieldRarity, "rarities")
	})
	mux.HandleFunc("GET /index/artists", func(w http.ResponseWriter, r *http.Request) {
		s.indexStringField(w, r, store.CardFieldArtist, "artists")
	})
	mux.HandleFunc("GET /index/energy", func(w http.ResponseWriter, r *http.Request) {
		s.indexIntField(w, r, store.CardFieldEnergy, "energy")
	})
	mux.HandleFunc("GET /index/might", func(w http.ResponseWriter, r *http.Request) {
		s.indexIntField(w, r, store.CardFieldMight, "might")
	})
	mux.HandleFunc("GET /index/power", func(w http.ResponseWriter, r *http.Request) {
		s.indexIntField(w, r, store.CardFieldPower, "power")
	})
	mux.HandleFunc("GET /index/tags", func(w http.ResponseWriter, r *http.Request) {
		s.indexArrayField(w, r, store.CardFieldTags, "tags")
	})
}

func (s *Server) indexCardNames(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	names, err := s.store.ListCardNames(r.Context())
	if err != nil {
		s.internalError(w, r, "index card-names failed", err)
		return
	}
	writeIndexStrings(w, "card-names", names)
}

func (s *Server) indexKeywords(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	keywords, err := s.store.ListKeywords(r.Context())
	if err != nil {
		s.internalError(w, r, "index keywords failed", err)
		return
	}
	writeIndexStrings(w, "keywords", keywords)
}

func (s *Server) indexStringField(w http.ResponseWriter, r *http.Request, field store.CardStringField, typeName string) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	values, err := s.store.DistinctStringField(r.Context(), field)
	if err != nil {
		s.internalError(w, r, "index string field failed", err)
		return
	}
	writeIndexStrings(w, typeName, values)
}

func (s *Server) indexIntField(w http.ResponseWriter, r *http.Request, field store.CardIntField, typeName string) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	values, err := s.store.DistinctIntField(r.Context(), field)
	if err != nil {
		s.internalError(w, r, "index int field failed", err)
		return
	}
	ixValues := make([]domain.IndexValue, 0, len(values))
	for _, v := range values {
		ixValues = append(ixValues, domain.IntIndexValue(v))
	}
	writeJSON(w, http.StatusOK, domain.Index{
		Total:  len(values),
		Type:   typeName,
		Values: ixValues,
	})
}

func (s *Server) indexArrayField(w http.ResponseWriter, r *http.Request, field store.CardArrayField, typeName string) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	values, err := s.store.DistinctArrayField(r.Context(), field)
	if err != nil {
		s.internalError(w, r, "index array field failed", err)
		return
	}
	writeIndexStrings(w, typeName, values)
}

func writeIndexStrings(w http.ResponseWriter, typeName string, values []string) {
	ixValues := make([]domain.IndexValue, 0, len(values))
	for _, v := range values {
		ixValues = append(ixValues, domain.StringIndexValue(v))
	}
	writeJSON(w, http.StatusOK, domain.Index{
		Total:  len(values),
		Type:   typeName,
		Values: ixValues,
	})
}
