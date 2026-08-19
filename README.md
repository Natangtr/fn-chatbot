# 🤖 FN Chatbot — Assistente BI via WhatsApp

> Chatbot inteligente para distribuidoras que conecta o WhatsApp diretamente ao BI interno.  
> Admins perguntam qualquer coisa — faturamento, estoque, metas, trocas, devoluções — e recebem respostas analíticas em segundos.

---

## ✨ O que ele faz

| Para Admins 🔐 | Para Vendedores 📦 |
|---|---|
| Faturamento total, por departamento e fornecedor | Faturamento pessoal vs meta |
| Projeção de fechamento do mês | DN / positivação da carteira |
| Top municípios por faturamento | Devoluções e trocas individuais |
| DN / positivação da equipe inteira | Fat por departamento |
| Meta × real por vendedor | Falta faturar no mês |
| Devoluções por motivo | — |
| Trocas por categoria e departamento | — |
| Estoque completo por departamento | — |

---

## 🏗️ Arquitetura

```
WhatsApp (usuário)
      │
      ▼
Evolution API  ──webhook──▶  fn-chatbot  ──REST──▶  BI Backend (CheckMetas)
                                  │                        │
                                  │◀──── dados ────────────┘
                                  │
                              Groq LLM (openai/gpt-oss-20b)
                                  │
                              resposta
                                  │
                                  ▼
                           WhatsApp (usuário)
```

**Fluxo:**
1. Usuário manda mensagem no WhatsApp
2. Evolution API dispara webhook `POST /webhook/chatbot`
3. Chatbot identifica o usuário pelo número (com suporte ao bug do 9° dígito 🇧🇷)
4. Detecta nível de acesso: **ADMIN** (dados completos) ou **VENDEDOR** (só os próprios dados)
5. Busca 12 endpoints do BI **em paralelo** via goroutines
6. Envia contexto + pergunta para o Groq
7. Devolve resposta formatada para WhatsApp

---

## 🔧 Stack

- **Go** + [Fiber](https://gofiber.io/) — servidor web leve e rápido
- **PostgreSQL** — lookup de usuários e nível de acesso
- **[Evolution API](https://evolution-api.com/)** — gateway WhatsApp
- **[Groq](https://console.groq.com/)** — LLM ultrarrápido (modelo: `openai/gpt-oss-20b`)
- **CheckMetas BI** — fonte de dados (REST API interna)

---

## 🚀 Como rodar

### Pré-requisitos

- Go 1.21+
- PostgreSQL com as tabelas `colaboradores`, `colaborador_contato`, `auth_usuarios`
- [Evolution API](https://evolution-api.com/) rodando e com instância pareada
- [CheckMetas BI](https://github.com/Natangtr/checkmetas) rodando em `localhost:3000`
- Conta no [Groq](https://console.groq.com/) (gratuito)

### 1. Clone e configure

```bash
git clone https://github.com/Natangtr/fn-chatbot.git
cd fn-chatbot

cp .env.example .env
# edite .env com suas credenciais
```

### 2. Instale dependências

```bash
go mod tidy
```

### 3. Compile e rode

```bash
go build -o bin/chatbot .
./bin/chatbot
# ➜ [chatbot] escutando :4500
```

### 4. Configure o webhook no Evolution

Aponte o webhook da instância para:
```
POST http://seu-servidor:4500/webhook/chatbot
```

Eventos necessários: `messages.upsert`

---

## 🗄️ Banco de dados

O chatbot usa 3 tabelas do PostgreSQL:

```sql
-- Lookup do usuário pelo número WhatsApp
SELECT co.id, co.nome,
       EXISTS(SELECT 1 FROM auth_usuarios u
              WHERE u.colaborador_id = co.id AND u.perfil = 'ADMIN') as eh_admin
FROM colaboradores co
JOIN colaborador_contato ct ON ct.colaborador_id = co.id
WHERE ct.telefone_whatsapp = $1   -- suporte ao bug do 9° dígito
```

**Cadastrar um admin:**
```sql
-- 1. Cria o colaborador
INSERT INTO colaboradores (nome, tipo, eh_varejo, eh_repositor)
VALUES ('Nome Admin', 'ADMIN', false, false)
RETURNING id;

-- 2. Vincula o WhatsApp (formato: 5511999999999)
INSERT INTO colaborador_contato (colaborador_id, telefone_whatsapp, ativo)
VALUES (<id_retornado>, '5511999999999', true);

-- 3. Garante conta com perfil ADMIN
UPDATE auth_usuarios SET colaborador_id = <id_retornado>
WHERE email = 'admin@empresa.com.br';
```

---

## 🔐 Níveis de acesso

| Perfil | O que vê |
|---|---|
| `ADMIN` | Todos os dados da empresa (12 endpoints em paralelo) |
| Vendedor (qualquer outro) | Apenas os próprios dados via `/webhook/digest/vendedor/:id` |

O nível é definido pelo campo `perfil` na tabela `auth_usuarios`.

---

## 🌐 Exposição pública (opcional)

Para receber webhooks da Evolution API sem VPN, use [Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/):

```bash
cloudflared tunnel run --url http://localhost:4500 <tunnel-id>
```

Ou configure no `~/.cloudflared/config.yml`:
```yaml
ingress:
  - hostname: chatbot.suaempresa.com.br
    service: http://localhost:4500
  - service: http_status:404
```

---

## ⚙️ Variáveis de ambiente

| Variável | Descrição | Obrigatória |
|---|---|---|
| `DATABASE_URL` | DSN do PostgreSQL | ✅ |
| `BI_EMAIL` | Email do usuário BI (N8N/admin) | ✅ |
| `BI_SENHA` | Senha do usuário BI | ✅ |
| `GROQ_KEY` | API key do Groq | ✅ |
| `EVOLUTION_KEY` | API key do Evolution | ✅ (ou `~/.evolution_apikey`) |
| `PORT` | Porta do servidor | ❌ (padrão: 4500) |

> ⚠️ **Nunca commite o `.env`** — ele está no `.gitignore`.

---

## 📊 Endpoints do BI consultados (admins)

| Endpoint | Dados |
|---|---|
| `/api/v1/kpi/faturamento` | Totais, margem, devoluções, trocas |
| `/api/v1/kpi/faturamento/departamentos` | Fat por departamento |
| `/api/v1/kpi/faturamento/fornecedores` | Fat por fornecedor |
| `/api/v1/kpi/dn` | DN / positivação geral |
| `/api/v1/metas/realizado` | Meta × realizado por vendedor |
| `/api/v1/kpi/estoque` | Estoque por departamento |
| `/api/v1/kpi/top-municipios` | Top cidades por faturamento |
| `/api/v1/kpi/devolucoes` | Devoluções totais |
| `/api/v1/kpi/devolucoes/top-motivos` | Top motivos de devolução |
| `/api/v1/kpi/trocas` | Trocas por categoria |
| `/api/v1/kpi/trocas/departamentos` | Trocas por departamento |
| `/api/v1/kpi/projecao` | Projeção de fechamento do mês |

Todos chamados **em paralelo** via goroutines — tempo total ~5s (limitado pelo endpoint mais lento).

---

## 🇧🇷 Bug do 9° dígito

O Evolution API envia números sem o 9° dígito em algumas regiões (`553511111111` em vez de `5535911111111`). O chatbot resolve isso automaticamente com uma query tolerante:

```sql
WHERE ct.telefone_whatsapp = $1
   OR ct.telefone_whatsapp = LEFT($1,4) || '9' || RIGHT($1, LENGTH($1)-4)
   OR ct.telefone_whatsapp = LEFT($1,4) || RIGHT($1, LENGTH($1)-5)
```

---

## 📝 Licença

MIT — use e adapte à vontade.

---

Feito com ☕ e Go para a **FN Distribuidora** — Sul de Minas Gerais 🌄
