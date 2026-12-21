package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// As ferramentas da máquina, a sério: o devclaude lê o --mcp-config que o hub
// lhe dá, arranca a ponte do servidor "remote" e fala MCP com ela, como o
// Claude Code faria. Assim os guiões "ficheiros" e "escreve" provam o caminho
// inteiro: app -> hub -> máquina (que pode não ser a de quem fez o pedido).

var errNoRemote = errors.New("este pedido não tem as ferramentas da máquina")

type mcpClient struct {
	cmd *exec.Cmd
	in  *json.Encoder
	out *bufio.Reader
	id  int
}

// openRemote arranca a ponte do servidor MCP "remote", se o pedido o tiver.
func openRemote() (*mcpClient, error) {
	path := arg("--mcp-config")
	if path == "" {
		return nil, errNoRemote
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Servers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	s, ok := cfg.Servers["remote"]
	if !ok {
		return nil, errNoRemote
	}
	cmd := exec.Command(s.Command, s.Args...)
	cmd.Env = os.Environ()
	for k, v := range s.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &mcpClient{cmd: cmd, in: json.NewEncoder(stdin), out: bufio.NewReaderSize(stdout, 1<<20)}
	if _, err := c.call("initialize", obj{"protocolVersion": "2024-11-05", "capabilities": obj{},
		"clientInfo": obj{"name": "devclaude", "version": "0"}}); err != nil {
		c.close()
		return nil, err
	}
	c.in.Encode(obj{"jsonrpc": "2.0", "method": "notifications/initialized"})
	return c, nil
}

func (c *mcpClient) close() {
	c.cmd.Process.Kill()
	c.cmd.Wait()
}

// call faz um pedido JSON-RPC e devolve o "result".
func (c *mcpClient) call(method string, params obj) (json.RawMessage, error) {
	c.id++
	id := c.id
	if err := c.in.Encode(obj{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	type reply struct {
		ID     *int            `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	got := make(chan reply, 1)
	fail := make(chan error, 1)
	go func() {
		for {
			line, err := c.out.ReadBytes('\n')
			if err != nil {
				fail <- err
				return
			}
			var r reply
			if json.Unmarshal(line, &r) == nil && r.ID != nil && *r.ID == id {
				got <- r
				return
			}
		}
	}()
	select {
	case r := <-got:
		if r.Error != nil {
			return nil, errors.New(r.Error.Message)
		}
		return r.Result, nil
	case err := <-fail:
		return nil, err
	case <-time.After(60 * time.Second):
		return nil, errors.New("a ponte das ferramentas não respondeu")
	}
}

// tools devolve os nomes das ferramentas da máquina neste pedido.
func (c *mcpClient) tools() ([]string, error) {
	res, err := c.call("tools/list", obj{})
	if err != nil {
		return nil, err
	}
	var r struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	json.Unmarshal(res, &r)
	names := make([]string, 0, len(r.Tools))
	for _, t := range r.Tools {
		names = append(names, t.Name)
	}
	return names, nil
}

// invoke chama uma ferramenta e devolve o texto da resposta.
func (c *mcpClient) invoke(name string, args obj) (string, bool, error) {
	res, err := c.call("tools/call", obj{"name": name, "arguments": args})
	if err != nil {
		return "", true, err
	}
	var r struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	json.Unmarshal(res, &r)
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String(), r.IsError, nil
}

// imageAsk diz que ferramenta de imagem o pedido quer: "print" tira uma captura
// do ecrã ("todos" apanha todos os monitores) e "imagem <caminho>" mostra um
// ficheiro da máquina.
func imageAsk(prompt string) (string, obj) {
	words := strings.Fields(prompt)
	for i, w := range words {
		switch strings.ToLower(strings.Trim(w, ".,:;!?")) {
		case "print":
			return "screenshot", obj{"all": strings.Contains(strings.ToLower(prompt), "todos")}
		case "imagem":
			if i+1 < len(words) {
				return "show_image", obj{"path": strings.Join(words[i+1:], " ")}
			}
		}
	}
	return "", nil
}

// imageScript chama uma ferramenta de imagem da máquina e conta o que o modelo
// recebeu: o texto e, se o hub a deu, a imagem (quem a mostra ao utilizador é
// o hub, com o evento compilot_image).
func imageScript(tool string, args obj, call func(name string, input obj)) string {
	c, err := openRemote()
	if errors.Is(err, errNoRemote) {
		return "Não consigo fazer isso agora: " + whyNoRemote() + "."
	}
	if err != nil {
		return "Não consegui falar com as ferramentas da máquina: " + err.Error()
	}
	defer c.close()
	names, err := c.tools()
	if err != nil {
		return "Não consegui listar as ferramentas da máquina: " + err.Error()
	}
	has := false
	for _, n := range names {
		has = has || n == tool
	}
	if !has {
		return "Neste pedido a máquina não me dá a ferramenta `" + tool + "` (as capturas do ecrã pedem escrita)."
	}
	call("mcp__remote__"+tool, args)
	res, err := c.call("tools/call", obj{"name": tool, "arguments": args})
	if err != nil {
		return "A máquina não respondeu: " + err.Error()
	}
	var r struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	json.Unmarshal(res, &r)
	var text, got string
	for _, p := range r.Content {
		if p.Type == "image" {
			got = fmt.Sprintf(" Eu recebi-a em %s, com %d KB.", p.MimeType, len(p.Data)*3/4/1024)
		} else {
			text += p.Text
		}
	}
	if r.IsError {
		return "A máquina respondeu com erro: " + text
	}
	return "Aqui está." + got + "\n\n`" + strings.TrimSpace(text) + "`"
}

// whyNoRemote explica, a partir do que o hub disse ao modelo, porque o pedido
// não tem as ferramentas da máquina.
func whyNoRemote() string {
	sys := arg("--append-system-prompt")
	switch {
	case strings.Contains(sys, "is offline right now"):
		return "a máquina desta conversa está offline, por isso não chego aos ficheiros dela"
	case strings.Contains(sys, "does not accept requests made from other devices"):
		return "a máquina desta conversa não aceita pedidos feitos noutros dispositivos"
	default:
		return "este pedido não tem as ferramentas de nenhuma máquina"
	}
}

// machineScript corre os guiões "ficheiros" e "escreve": usa as ferramentas
// verdadeiras da máquina e devolve o texto da resposta. call anuncia cada
// chamada à interface (o cartão da ferramenta).
func machineScript(write bool, call func(name string, input obj)) string {
	c, err := openRemote()
	if errors.Is(err, errNoRemote) {
		return "Não consigo fazer isso agora: " + whyNoRemote() + "."
	}
	if err != nil {
		return "Não consegui falar com as ferramentas da máquina: " + err.Error()
	}
	defer c.close()
	names, err := c.tools()
	if err != nil {
		return "Não consegui listar as ferramentas da máquina: " + err.Error()
	}
	canWrite := false
	for _, n := range names {
		if n == "write_file" {
			canWrite = true
		}
	}
	var b strings.Builder
	if write {
		if !canWrite {
			return "Não posso escrever: neste pedido só tenho as ferramentas de leitura da máquina (" +
				fmt.Sprint(len(names)) + ")."
		}
		file := "nota-da-app.txt"
		call("mcp__remote__write_file", obj{"path": file})
		text, isErr, err := c.invoke("write_file", obj{"path": file,
			"content": "Escrito a partir da app móvel em " + time.Now().Format("2006-01-02 15:04:05") + ".\n"})
		if err != nil || isErr {
			return "A máquina recusou a escrita: " + text + fmt.Sprint(err)
		}
		b.WriteString("Escrevi o ficheiro `" + file + "` na pasta do projeto, na máquina. ")
	}
	call("mcp__remote__list_dir", obj{"path": "."})
	text, isErr, err := c.invoke("list_dir", obj{})
	if err != nil {
		return "A máquina não respondeu: " + err.Error()
	}
	if isErr {
		return "A máquina respondeu com erro: " + text
	}
	mode := "só de leitura"
	if canWrite {
		mode = "com escrita"
	}
	b.WriteString(fmt.Sprintf("A pasta do projeto na máquina (%d ferramentas, %s):\n\n```\n%s\n```\n", len(names), mode, strings.TrimSpace(text)))
	return b.String()
}
