// Demo of print-api: go run ./example, then open http://127.0.0.1:8120
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"html/template"
	"log"
	"net/http"
	"os"
	"time"

	fileapi "github.com/SORNISITH/file-api"
	printapi "github.com/SORNISITH/print-api"
	themeui "github.com/SORNISITH/theme-ui"
	"github.com/gin-gonic/gin"
	_ "modernc.org/sqlite"
)

//go:embed index.html
var pageText string

var page = template.Must(template.New("page").Parse(pageText))

// check [Private]: stops the demo on a setup error.
func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	check(err)
	db.SetMaxOpenConns(1)
	dir, err := os.MkdirTemp("", "print-demo-*")
	check(err)
	r := gin.New()
	check(themeui.New(themeui.Config{Router: r, Pick: func(c *gin.Context) themeui.Theme {
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		return theme
	}}).Init())
	prints := printapi.New(printapi.Config{
		Router: r, DB: db, Dialect: "sqlite", Admin: func(*gin.Context) {},
		Store: fileapi.Disk{Dir: dir}, TimeZone: time.UTC,
		Pages: func(context.Context, string) ([][2]float64, error) { return [][2]float64{{210, 297}}, nil },
	})
	check(prints.Init())
	ctx := context.Background()
	job := printapi.Job{Product: "cards", W: 90, H: 54, Quantity: 200, Choices: "sides=1 paper=matt corners=square"}
	price, err := prints.Price(job)
	check(err)
	order, err := prints.Open(ctx, printapi.Order{Job: job, Name: "Dara", Phone: "012 345 678"}, price.Total, nil, "")
	check(err)
	r.GET("/", func(c *gin.Context) {
		if name, set := c.GetQuery("theme"); set {
			if theme, ok := themeui.Find(name); ok {
				c.SetCookie("theme", theme.Name, 0, "/", "", false, true)
			} else {
				c.SetCookie("theme", "", -1, "/", "", false, true)
			}
			c.Redirect(http.StatusSeeOther, "/")
			return
		}
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		c.Header("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(c.Writer, gin.H{"Themes": themeui.Themes, "Theme": theme, "Code": order.Code, "Phone": order.Phone}); err != nil {
			log.Print(err)
		}
	})
	check(r.Run("127.0.0.1:8120"))
}
