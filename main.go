package main

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/gofiber/fiber/v2"
	_ "github.com/lib/pq"
)

func main() {
	// Variáveis de ambiente obrigatórias
	dbURL := mustEnv("DATABASE_URL")
	groqKey := mustEnv("GROQ_KEY")
	n8nEmail := mustEnv("BI_EMAIL")
	n8nSenha := mustEnv("BI_SENHA")

	// Evolution API key: variável ou arquivo
	evolutionKey := os.Getenv("EVOLUTION_KEY")
	if evolutionKey == "" {
		if data, err := os.ReadFile(os.Getenv("HOME") + "/.evolution_apikey"); err == nil {
			evolutionKey = strings.TrimSpace(string(data))
		}
	}
	if evolutionKey == "" {
		log.Fatal("EVOLUTION_KEY não definida")
	}

	// Banco de dados
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		log.Fatalf("DB open: %v", err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		log.Fatalf("DB ping: %v", err)
	}
	log.Println("[chatbot] banco conectado")

	// Servidor Fiber
	app := fiber.New(fiber.Config{DisableStartupMessage: true})

	app.Post("/webhook/chatbot", WebhookChatbotHandler(db, groqKey, evolutionKey, n8nEmail, n8nSenha))

	port := os.Getenv("PORT")
	if port == "" {
		port = "4500"
	}
	log.Printf("[chatbot] escutando :%s", port)
	log.Fatal(app.Listen(fmt.Sprintf(":%s", port)))
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("variável %s não definida", key)
	}
	return v
}
