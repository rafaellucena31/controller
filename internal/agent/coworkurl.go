package agent

import (
	"encoding/json"
	"net/url"
	"strings"
)

// shareBase devolve o endereço web do relay por onde este agent chega ao hub
// (wss://relay -> https://relay), ou "" numa ligação direta. É o endereço que
// esta máquina sabe que alcança: o hub pode estar no mesmo relay por outro
// nome, e é esse que ele põe nos links de coworking.
func (t Target) shareBase() string {
	if t.HubAddr != "" || !t.Relay.Enabled() {
		return ""
	}
	u, err := url.Parse(t.Relay.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "wss", "https":
		return "https://" + u.Host
	case "ws", "http":
		return "http://" + u.Host
	}
	return ""
}

// localShareURLs troca, numa resposta cowork.* do hub, o endereço de cada link
// por base, mantendo o caminho e a chave (/s/<id>#<segredo>). Serve para um
// link (cowork.create, cowork.attach) e para a lista (cowork.list,
// cowork.watch). O que não for um link fica como veio.
func localShareURLs(base string, out []byte) []byte {
	if base == "" {
		return out
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(out, &obj) != nil || obj == nil {
		return out
	}
	changed := localShareURL(base, obj)
	var list []map[string]json.RawMessage
	if raw, ok := obj["shares"]; ok && json.Unmarshal(raw, &list) == nil {
		any := false
		for _, s := range list {
			if localShareURL(base, s) {
				any = true
			}
		}
		if any {
			if b, err := json.Marshal(list); err == nil {
				obj["shares"] = b
				changed = true
			}
		}
	}
	if !changed {
		return out
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return out
	}
	return b
}

// localShareURL troca o endereço do campo "url" de um link. Diz se mudou.
func localShareURL(base string, s map[string]json.RawMessage) bool {
	var link string
	if json.Unmarshal(s["url"], &link) != nil {
		return false
	}
	u, err := url.Parse(link)
	if err != nil || u.Host == "" || !strings.HasPrefix(u.Path, "/s/") {
		return false
	}
	local := base + link[strings.Index(link, u.Host)+len(u.Host):]
	if local == link {
		return false
	}
	b, err := json.Marshal(local)
	if err != nil {
		return false
	}
	s["url"] = b
	return true
}
