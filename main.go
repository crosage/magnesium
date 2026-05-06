package main

import (
	"github.com/gofiber/fiber/v2"
	"go_/database"
	"go_/handlers"
	"os"
	"strings"
)

func main() {
	app := fiber.New()
	database.InitDatabase()
	handlers.InitHandlers(app)
	addr := strings.TrimSpace(os.Getenv("PIXIV_HELPER_ADDR"))
	if addr == "" {
		addr = ":23333"
	}
	app.Listen(addr)
}
