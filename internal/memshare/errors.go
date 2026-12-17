package memshare

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
)

// HeaderMem marca as respostas da memória externa do relay: um erro sem ele
// vem de outro lado (um proxy, um relay antigo) e nunca dispara um registo
// novo nem um congelamento.
const HeaderMem = "X-Compilot-Mem"

// Code é um código de erro do protocolo.
type Code string

const (
	CodeUnknownConnector Code = "unknown_connector" // 404: o relay não conhece o conector
	CodeGoneBlob         Code = "gone_blob"         // 404: o blob saiu com a geração seguinte
	CodeNotPublished     Code = "not_published"     // 404: registado, mas ainda sem nenhum commit
	CodeBadToken         Code = "bad_token"         // 401: token errado
	CodeRevoked          Code = "revoked"           // 410: revogado, para sempre
	CodeStaleSeq         Code = "stale_seq"         // 409: sequência menor, ou igual com outro manifesto
	CodeMissingBlob      Code = "missing_blob"      // 409: o commit refere um blob que não está lá
	CodeExists           Code = "exists"            // 409: registar um id que já existe
	CodeBadRequest       Code = "bad_request"       // 400: pedido mal formado (o nome do blob não é o hash, …)
	CodeTooLarge         Code = "too_large"         // 413: passa de um limite
	CodeQuota            Code = "quota"             // 507: o relay ou o conector estão cheios
	CodeBusy             Code = "busy"              // 503: demasiados pedidos ou tentativas erradas
	CodeInternal         Code = "internal"          // 500: falha do próprio relay (disco, estado ilegível)
)

var statusOf = map[Code]int{
	CodeUnknownConnector: http.StatusNotFound,
	CodeGoneBlob:         http.StatusNotFound,
	CodeNotPublished:     http.StatusNotFound,
	CodeBadToken:         http.StatusUnauthorized,
	CodeRevoked:          http.StatusGone,
	CodeStaleSeq:         http.StatusConflict,
	CodeMissingBlob:      http.StatusConflict,
	CodeExists:           http.StatusConflict,
	CodeBadRequest:       http.StatusBadRequest,
	CodeTooLarge:         http.StatusRequestEntityTooLarge,
	CodeQuota:            http.StatusInsufficientStorage,
	CodeBusy:             http.StatusServiceUnavailable,
	CodeInternal:         http.StatusInternalServerError,
}

// Status é o código HTTP de um erro do protocolo.
func (c Code) Status() int {
	if s, ok := statusOf[c]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// Error é um erro do protocolo vindo do relay.
type Error struct {
	Code   Code
	Status int
}

func (e *Error) Error() string { return "relay: " + string(e.Code) }

// WriteError responde com um erro do protocolo (lado do relay).
func WriteError(w http.ResponseWriter, c Code) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(HeaderMem, "1")
	w.WriteHeader(c.Status())
	json.NewEncoder(w).Encode(map[string]Code{"error": c})
}

// ReadError lê o erro de uma resposta falhada (lado do hub). Devolve nil se a
// resposta não vier da memória externa do relay (sem HeaderMem, ou sem um
// código conhecido): é um proxy, um relay sem memória ou outra coisa.
func ReadError(resp *http.Response) *Error {
	if resp.Header.Get(HeaderMem) != "1" {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(raw) > 4096 {
		return nil
	}
	var body struct {
		Error Code `json:"error"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if dec.Decode(&body) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil // só um documento JSON, inteiro: nada colado depois
	}
	if _, ok := statusOf[body.Error]; !ok || body.Error.Status() != resp.StatusCode {
		return nil
	}
	return &Error{Code: body.Error, Status: resp.StatusCode}
}
