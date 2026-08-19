package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v2"
)

const (
	groqAPIURL    = "https://api.groq.com/openai/v1/chat/completions"
	groqModel     = "openai/gpt-oss-20b"
	evolutionURL  = "http://localhost:8080"
	evolutionInst = "checkmetas"
	biBaseURL     = "http://localhost:3000"
)

// ── Token cache do BI ────────────────────────────────────────────────────────
var (
	biToken    string
	biTokenExp time.Time
	biTokenMu  sync.Mutex
)

func getBIToken(email, senha string) (string, error) {
	biTokenMu.Lock()
	defer biTokenMu.Unlock()
	if biToken != "" && time.Now().Before(biTokenExp) {
		return biToken, nil
	}
	body, _ := json.Marshal(map[string]string{"email": email, "senha": senha})
	req, _ := http.NewRequest("POST", biBaseURL+"/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("bi login: %w", err)
	}
	defer resp.Body.Close()
	var r struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || r.Data.AccessToken == "" {
		return "", fmt.Errorf("bi login: token vazio")
	}
	biToken = r.Data.AccessToken
	biTokenExp = time.Now().Add(22 * time.Hour)
	log.Printf("[chatbot] BI token renovado")
	return biToken, nil
}

// biGET chama um endpoint do BI e retorna o campo "data".
// Se data for array JSON, retorna {"items": [...]}.
func biGET(token, path string) (map[string]interface{}, error) {
	req, _ := http.NewRequest("GET", biBaseURL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Data == nil {
		return nil, fmt.Errorf("biGET parse: %w", err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(envelope.Data, &m); err == nil {
		return m, nil
	}
	var a []interface{}
	if err := json.Unmarshal(envelope.Data, &a); err == nil {
		return map[string]interface{}{"items": a}, nil
	}
	return nil, fmt.Errorf("biGET: formato inesperado em %s", path)
}

// ── helpers de navegação JSON ────────────────────────────────────────────────

func gf(m map[string]interface{}, keys ...string) float64 {
	var cur interface{} = m
	for _, k := range keys {
		mm, ok := cur.(map[string]interface{})
		if !ok {
			return 0
		}
		cur = mm[k]
	}
	switch v := cur.(type) {
	case float64:
		return v
	case json.Number:
		f, _ := v.Float64()
		return f
	}
	return 0
}

func gi(m map[string]interface{}, keys ...string) int { return int(gf(m, keys...)) }

func gs(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func arr(m map[string]interface{}, key string) []interface{} {
	if v, ok := m[key]; ok {
		if a, ok := v.([]interface{}); ok {
			return a
		}
	}
	return nil
}

func item(v interface{}) map[string]interface{} {
	if m, ok := v.(map[string]interface{}); ok {
		return m
	}
	return nil
}

// ── HANDLER PRINCIPAL ────────────────────────────────────────────────────────

func WebhookChatbotHandler(db *sql.DB, groqKey, evolutionKey, n8nEmail, n8nSenha string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var payload struct {
			Event string `json:"event"`
			Data  struct {
				Key struct {
					RemoteJid string `json:"remoteJid"`
					FromMe    bool   `json:"fromMe"`
				} `json:"key"`
				Message struct {
					Conversation        string `json:"conversation"`
					ExtendedTextMessage *struct {
						Text string `json:"text"`
					} `json:"extendedTextMessage"`
				} `json:"message"`
			} `json:"data"`
		}
		if err := c.BodyParser(&payload); err != nil {
			return c.SendStatus(fiber.StatusOK)
		}
		if payload.Event != "messages.upsert" || payload.Data.Key.FromMe {
			return c.SendStatus(fiber.StatusOK)
		}
		remoteJid := payload.Data.Key.RemoteJid
		if remoteJid == "" || strings.Contains(remoteJid, "@g.us") {
			return c.SendStatus(fiber.StatusOK)
		}
		msg := payload.Data.Message.Conversation
		if msg == "" && payload.Data.Message.ExtendedTextMessage != nil {
			msg = payload.Data.Message.ExtendedTextMessage.Text
		}
		msg = strings.TrimSpace(msg)
		if msg == "" {
			return c.SendStatus(fiber.StatusOK)
		}

		c.SendStatus(fiber.StatusOK)

		go func() {
			phone := strings.Split(remoteJid, "@")[0]
			hoje := time.Now().In(time.FixedZone("BRT", -3*3600)).Format("02/01/2006")
			log.Printf("[chatbot] mensagem de %s: %q", phone, msg)

			// Lookup tolerante ao bug do dígito 9 brasileiro
			var colabID int
			var nomeVendedor string
			var perfilAdmin bool
			err := db.QueryRow(`
				SELECT co.id, co.nome,
				       EXISTS(SELECT 1 FROM auth_usuarios u WHERE u.colaborador_id=co.id AND u.perfil='ADMIN') as eh_admin
				FROM colaboradores co
				JOIN colaborador_contato ct ON ct.colaborador_id = co.id
				WHERE ct.telefone_whatsapp = $1
				   OR ct.telefone_whatsapp = LEFT($1,4) || '9' || RIGHT($1, LENGTH($1)-4)
				   OR ct.telefone_whatsapp = LEFT($1,4) || RIGHT($1, LENGTH($1)-5)
				LIMIT 1
			`, phone).Scan(&colabID, &nomeVendedor, &perfilAdmin)

			if err != nil {
				log.Printf("[chatbot] telefone %s não encontrado: %v", phone, err)
				enviarWhatsApp(remoteJid, "Olá! Não encontrei seu cadastro no sistema. Fale com o administrador para solicitar acesso.", evolutionKey)
				return
			}
			log.Printf("[chatbot] encontrado: colab=%d nome=%s admin=%v", colabID, nomeVendedor, perfilAdmin)

			token, err := getBIToken(n8nEmail, n8nSenha)
			if err != nil {
				log.Printf("[chatbot] erro token BI: %v", err)
				enviarWhatsApp(remoteJid, "Não consegui acessar os dados agora. Tente novamente.", evolutionKey)
				return
			}

			now := time.Now().In(time.FixedZone("BRT", -3*3600))
			ini := fmt.Sprintf("%d-%02d-01", now.Year(), now.Month())
			fim := now.Format("2006-01-02")
			mes := fmt.Sprintf("%d-%02d", now.Year(), now.Month())
			filtro := fmt.Sprintf("?ini=%s&fim=%s&mes=%s&data_inicio=%s&data_fim=%s", ini, fim, mes, ini, fim)

			var systemPrompt string

			if perfilAdmin {
				ctx, err := montarContextoAdmin(token, filtro, hoje)
				if err != nil {
					log.Printf("[chatbot] contexto admin erro: %v", err)
					enviarWhatsApp(remoteJid, "Não consegui buscar os dados agora. Tente novamente.", evolutionKey)
					return
				}
				systemPrompt = `Você é o assistente BI da FN Distribuidora, distribuidora no Sul de Minas Gerais.

CONTEXTO DA EMPRESA:
- Filiais de faturamento: 1 e 3. Depósito físico: Filial 4 (todo o estoque é de Minas)
- "Só Minas", "estoque Minas", "depósito" = Filial 4
- DN = positivação (clientes que compraram). Meta DN = carteira alvo
- Fat líquido = fat bruto - devoluções - trocas

DADOS DO BI — ` + hoje + ":\n" + ctx + `

Instruções:
- Responda em português, direto e analítico
- Use APENAS os dados acima para responder
- Máximo 6 linhas para WhatsApp
- Use R$ com separador de milhar quando relevante`
			} else {
				ctx, err := montarContextoVendedor(token, colabID, filtro, hoje, nomeVendedor)
				if err != nil {
					log.Printf("[chatbot] contexto vendedor erro: %v", err)
					enviarWhatsApp(remoteJid, "Não consegui buscar seus dados. Tente novamente.", evolutionKey)
					return
				}
				systemPrompt = "Você é o assistente de vendas da FN Distribuidora.\n\n" +
					"REGRA DE PRIVACIDADE: Responda SOMENTE sobre os dados de " + nomeVendedor + ". Jamais mencione outros vendedores.\n\n" +
					"SEUS DADOS — " + hoje + ":\n" + ctx + "\n\n" +
					"Instruções:\n- Responda em português, amigável e conciso (máximo 4 linhas)\n- Use os dados acima"
			}

			log.Printf("[chatbot] chamando groq modelo=%s prompt_len=%d", groqModel, len(systemPrompt))
			resposta, err := chamarGroq(systemPrompt, msg, groqKey)
			if err != nil || resposta == "" {
				log.Printf("[chatbot] groq falhou: err=%v", err)
				enviarWhatsApp(remoteJid, "Não consegui processar sua pergunta agora. Tente novamente.", evolutionKey)
				return
			}
			log.Printf("[chatbot] resposta groq len=%d", len(resposta))
			enviarWhatsApp(remoteJid, resposta, evolutionKey)
			log.Printf("[chatbot] mensagem enviada para %s", remoteJid)
		}()

		return nil
	}
}

// ── CONTEXTO ADMIN — busca todos os endpoints do BI em paralelo ──────────────

func montarContextoAdmin(token, filtro, hoje string) (string, error) {
	type resultado struct {
		chave string
		data  map[string]interface{}
		err   error
	}

	endpoints := map[string]string{
		"fat":         "/api/v1/kpi/faturamento" + filtro,
		"fat_dept":    "/api/v1/kpi/faturamento/departamentos" + filtro,
		"fat_forn":    "/api/v1/kpi/faturamento/fornecedores" + filtro,
		"dn":          "/api/v1/kpi/dn" + filtro,
		"metas":       "/api/v1/metas/realizado" + filtro + "&tipo=FATURAMENTO",
		"estoque":     "/api/v1/kpi/estoque",
		"municipios":  "/api/v1/kpi/top-municipios" + filtro,
		"devolucoes":  "/api/v1/kpi/devolucoes" + filtro,
		"top_motivos": "/api/v1/kpi/devolucoes/top-motivos" + filtro,
		"trocas":      "/api/v1/kpi/trocas" + filtro,
		"trocas_dept": "/api/v1/kpi/trocas/departamentos" + filtro,
		"projecao":    "/api/v1/kpi/projecao" + filtro,
	}

	ch := make(chan resultado, len(endpoints))
	for chave, path := range endpoints {
		go func(chave, path string) {
			d, err := biGET(token, path)
			ch <- resultado{chave, d, err}
		}(chave, path)
	}

	dados := make(map[string]map[string]interface{})
	for range endpoints {
		r := <-ch
		if r.err != nil {
			log.Printf("[chatbot] BI %s erro: %v", r.chave, r.err)
		} else {
			dados[r.chave] = r.data
		}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("DATA: %s\n\n", hoje))

	if fat := dados["fat"]; fat != nil {
		tot := item(fat["totais"])
		if tot == nil {
			tot = fat
		}
		b.WriteString("=== FATURAMENTO ===\n")
		b.WriteString(fmt.Sprintf("Fat líquido: R$%.0f | Meta: R$%.0f | Ating: %.1f%%\n",
			gf(tot, "fat_liquido"), gf(tot, "meta"), gf(tot, "atingimento_pct")))
		b.WriteString(fmt.Sprintf("Devoluções: R$%.0f (%.1f%%) | Trocas: R$%.0f (%.1f%%)\n",
			gf(tot, "devolucao"), gf(tot, "dev_pct"), gf(tot, "troca"), gf(tot, "troca_pct")))
		b.WriteString(fmt.Sprintf("Margem: R$%.0f (%.1f%%)\n", gf(tot, "margem_valor"), gf(tot, "margem_pct")))
	}
	if pr := dados["projecao"]; pr != nil {
		b.WriteString(fmt.Sprintf("Projeção fim-mês: fator %.2fx | Dias úteis %d/%d\n\n",
			gf(pr, "fator"), gi(pr, "dias_uteis_decorridos"), gi(pr, "dias_uteis_mes")))
	} else {
		b.WriteString("\n")
	}

	if fd := dados["fat_dept"]; fd != nil {
		if depts := arr(fd, "departamentos"); len(depts) > 0 {
			b.WriteString("=== FAT POR DEPARTAMENTO (Top 8) ===\n")
			for i, d := range depts {
				if i >= 8 {
					break
				}
				m := item(d)
				if m != nil {
					b.WriteString(fmt.Sprintf("• %s: R$%.0f | Margem %.1f%%\n",
						gs(m, "nome"), gf(m, "fat_bruto"), gf(m, "margem_pct")))
				}
			}
			b.WriteString("\n")
		}
	}

	if ff := dados["fat_forn"]; ff != nil {
		if forns := arr(ff, "fornecedores"); len(forns) > 0 {
			b.WriteString("=== FAT POR FORNECEDOR (Top 10) ===\n")
			for i, f := range forns {
				if i >= 10 {
					break
				}
				m := item(f)
				if m != nil {
					b.WriteString(fmt.Sprintf("• %s: R$%.0f (margem %.1f%%)\n",
						gs(m, "nome"), gf(m, "fat_bruto"), gf(m, "margem_pct")))
				}
			}
			b.WriteString("\n")
		}
	}

	if mc := dados["municipios"]; mc != nil {
		if muns := arr(mc, "top_municipios"); len(muns) > 0 {
			b.WriteString("=== TOP MUNICÍPIOS ===\n")
			for i, d := range muns {
				if i >= 10 {
					break
				}
				m := item(d)
				if m != nil {
					b.WriteString(fmt.Sprintf("• %s: R$%.0f (%.1f%%)\n",
						gs(m, "municipio"), gf(m, "bruto"), gf(m, "pct")))
				}
			}
			b.WriteString("\n")
		}
	}

	if dn := dados["dn"]; dn != nil {
		b.WriteString("=== DN / POSITIVAÇÃO ===\n")
		b.WriteString(fmt.Sprintf("Positivados: %d / %d carteira (%.1f%%)\n\n",
			gi(dn, "positivados"), gi(dn, "carteira"), gf(dn, "atingimento_pct")))
	}

	if mt := dados["metas"]; mt != nil {
		if vendedores := arr(mt, "items"); len(vendedores) > 0 {
			b.WriteString("=== META × REAL POR VENDEDOR ===\n")
			for i, v := range vendedores {
				if i >= 20 {
					break
				}
				m := item(v)
				if m == nil {
					continue
				}
				meta := gf(m, "valor_meta")
				real := gf(m, "valor_realizado")
				if meta > 0 || real > 0 {
					b.WriteString(fmt.Sprintf("• %s: R$%.0f/R$%.0f (%.0f%%) [%s]\n",
						gs(m, "nome_colaborador"), real, meta,
						gf(m, "percentual"), gs(m, "status")))
				}
			}
			b.WriteString("\n")
		}
	}

	if dv := dados["devolucoes"]; dv != nil {
		b.WriteString("=== DEVOLUÇÕES ===\n")
		b.WriteString(fmt.Sprintf("Total comercial: R$%.0f (%.2f%% do fat)\n",
			gf(dv, "total_dev_comercial"), gf(dv, "pct_sobre_faturamento")))
	}
	if tm := dados["top_motivos"]; tm != nil {
		if motivos := arr(tm, "motivos"); len(motivos) > 0 {
			b.WriteString("Top motivos:\n")
			for i, d := range motivos {
				if i >= 5 {
					break
				}
				m := item(d)
				if m != nil {
					b.WriteString(fmt.Sprintf("  • %s: R$%.0f (%.1f%%)\n",
						gs(m, "descricao"), gf(m, "valor"), gf(m, "percentual")))
				}
			}
		}
		b.WriteString("\n")
	}

	if tr := dados["trocas"]; tr != nil {
		b.WriteString("=== TROCAS ===\n")
		for _, c := range arr(tr, "categorias") {
			m := item(c)
			if m != nil {
				b.WriteString(fmt.Sprintf("• %s: R$%.0f (%.1f%% fat)\n",
					gs(m, "categoria"), gf(m, "valor_troca"), gf(m, "pct_troca")))
			}
		}
	}
	if td := dados["trocas_dept"]; td != nil {
		if depts := arr(td, "trocas_por_departamento"); len(depts) > 0 {
			b.WriteString("Por departamento:\n")
			for i, d := range depts {
				if i >= 6 {
					break
				}
				m := item(d)
				if m != nil {
					b.WriteString(fmt.Sprintf("  • %s: R$%.0f\n",
						gs(m, "departamento"), gf(m, "valor")))
				}
			}
		}
		b.WriteString("\n")
	}

	if est := dados["estoque"]; est != nil {
		resumo := item(est["resumo"])
		if resumo == nil {
			resumo = est
		}
		b.WriteString("=== ESTOQUE (Depósito Minas) ===\n")
		b.WriteString(fmt.Sprintf("SKUs c/ saldo: %d | Valor custo: R$%.0f | Valor venda: R$%.0f\n",
			gi(resumo, "total_skus"), gf(resumo, "valor_total"), gf(resumo, "valor_venda")))
		b.WriteString(fmt.Sprintf("Ruptura: %d itens | Abaixo mín: %d itens\n",
			gi(resumo, "itens_ruptura"), gi(resumo, "itens_abaixo_min")))
		if depts := arr(est, "por_departamento"); len(depts) > 0 {
			b.WriteString("Por departamento:\n")
			for i, d := range depts {
				if i >= 8 {
					break
				}
				m := item(d)
				if m != nil {
					b.WriteString(fmt.Sprintf("  • %s: %d SKUs Qt%.0f Valor R$%.0f\n",
						gs(m, "nome"), gi(m, "skus"), gf(m, "qt"), gf(m, "valor")))
				}
			}
		}
	}

	return b.String(), nil
}

// ── CONTEXTO VENDEDOR ────────────────────────────────────────────────────────

func montarContextoVendedor(token string, colabID int, filtro, hoje, nome string) (string, error) {
	path := fmt.Sprintf("/api/v1/webhook/digest/vendedor/%d%s", colabID, filtro)
	data, err := biGET(token, path)
	if err != nil {
		return "", err
	}
	if data == nil {
		return "", fmt.Errorf("digest vazio para colab %d", colabID)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Faturamento: R$%.0f / R$%.0f meta (%.1f%%)\n",
		gf(data, "fat_real"), gf(data, "fat_meta"), gf(data, "atingimento_pct")))
	b.WriteString(fmt.Sprintf("Falta faturar: R$%.0f\n", gf(data, "fat_falta")))
	b.WriteString(fmt.Sprintf("DN Positivação: %d/%d clientes (%.1f%%)\n",
		gi(data, "positivados"), gi(data, "carteira"), gf(data, "positiv_pct")))
	b.WriteString(fmt.Sprintf("Devoluções: R$%.0f (%.1f%% do fat)\n",
		gf(data, "dev_real"), gf(data, "dev_pct")))
	b.WriteString(fmt.Sprintf("Trocas: R$%.0f (%.1f%% do fat)\n",
		gf(data, "troca_real"), gf(data, "troca_pct")))

	if depts := arr(data, "departamentos"); len(depts) > 0 {
		b.WriteString("Fat por departamento:\n")
		for _, d := range depts {
			m := item(d)
			if m != nil {
				b.WriteString(fmt.Sprintf("  • %s: R$%.0f/R$%.0f (%.0f%%)\n",
					gs(m, "nome"), gf(m, "real"), gf(m, "meta"), gf(m, "pct")))
			}
		}
	}
	return b.String(), nil
}

// ── GROQ ─────────────────────────────────────────────────────────────────────

func chamarGroq(systemPrompt, userMsg, apiKey string) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model":      groqModel,
		"max_tokens": 400,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userMsg},
		},
	})

	client := &http.Client{Timeout: 40 * time.Second}
	for tentativa := 0; tentativa < 2; tentativa++ {
		req, _ := http.NewRequest("POST", groqAPIURL, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		var result struct {
			Choices []struct {
				Message struct{ Content string `json:"content"` } `json:"message"`
			} `json:"choices"`
			Error *struct{ Message string `json:"message"` } `json:"error"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return "", err
		}
		if result.Error != nil {
			msg := result.Error.Message
			log.Printf("[chatbot] groq erro (t%d): %s", tentativa+1, msg)
			if strings.Contains(msg, "Rate limit") && tentativa == 0 {
				time.Sleep(20 * time.Second)
				continue
			}
			return "", fmt.Errorf("groq: %s", msg)
		}
		if len(result.Choices) == 0 {
			return "", fmt.Errorf("groq: sem choices")
		}
		return result.Choices[0].Message.Content, nil
	}
	return "", fmt.Errorf("groq: rate limit persistente")
}

// ── EVOLUTION ─────────────────────────────────────────────────────────────────

func enviarWhatsApp(remoteJid, texto, apiKey string) {
	body, _ := json.Marshal(map[string]string{"number": remoteJid, "text": texto})
	req, _ := http.NewRequest("POST", evolutionURL+"/message/sendText/"+evolutionInst, bytes.NewReader(body))
	req.Header.Set("apikey", apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, _ := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if resp != nil {
		resp.Body.Close()
	}
}
