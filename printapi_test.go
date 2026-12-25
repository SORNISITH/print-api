package printapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	dbconnector "github.com/SORNISITH/db-connector"
	fileapi "github.com/SORNISITH/file-api"
	"github.com/gin-gonic/gin"
)

func call(t *testing.T, r http.Handler, user, method, path, body string, status int, into any) string {
	t.Helper()
	q := httptest.NewRequest(method, path, strings.NewReader(body))
	q.Header.Set("X-User", user)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, q)
	if w.Code != status {
		t.Fatalf("%s %s %s: %d, want %d: %s", user, method, path, w.Code, status, w.Body)
	}
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err, w.Body)
		}
	}
	return w.Body.String()
}

func onlyBoss(c *gin.Context) {
	if c.GetHeader("X-User") != "boss" {
		c.AbortWithStatus(http.StatusForbidden)
	}
}

func send(t *testing.T, r http.Handler, user, path string, fields map[string]string, file []byte, status int, into any) string {
	t.Helper()
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	for name, value := range fields {
		_ = form.WriteField(name, value)
	}
	if file != nil {
		part, _ := form.CreateFormFile("file", `../my "card".png`)
		_, _ = part.Write(file)
	}
	form.Close()
	q := httptest.NewRequest("POST", path, &b)
	q.Header.Set("X-User", user)
	q.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, q)
	if w.Code != status {
		t.Fatalf("%s: %d, want %d: %s", path, w.Code, status, w.Body)
	}
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	return w.Body.String()
}

func picture(w, h int) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)))
	return b.Bytes()
}

func count(t *testing.T, dir string, want int) {
	t.Helper()
	files, _ := os.ReadDir(dir)
	if len(files) != want {
		t.Fatalf("%d saved files, want %d", len(files), want)
	}
}

func TestPrintStory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, prefix string) {
		free := func(*gin.Context) {}
		r, told, dir := gin.New(), []string{}, t.TempDir()
		m := New(Config{Router: r.Group("/shop"), DB: db, Dialect: dialect, Table: prefix + "orders", Admin: onlyBoss, Limit: free, UploadLimit: free, Store: fileapi.Disk{Dir: dir}, MaxSize: 1 << 20,
			OnChange: func(_ context.Context, o Order) { told = append(told, o.Status) }})
		if err := m.Init(); err != nil {
			t.Fatal(err)
		}
		const path = "/shop/api/print"
		call(t, r, "", "GET", path+"/products", "", 200, nil)
		job := `"product":"cards","w":90,"h":54,"quantity":200,"choices":"sides=2 paper=matt corners=round"`
		var price Price
		call(t, r, "", "POST", path+"/price", `{`+job+`}`, 200, &price)
		if price.Total != 200*9+200+300 {
			t.Fatal(price)
		}
		order := `{` + job + `,"name":"Ann","phone":"012 345 678","price":2300,"status":"done","agreed":true,"paid":9999,"code":"X"}`
		send(t, r, "", path+"/orders", map[string]string{"order": strings.Replace(order, "2300", "1", 1)}, nil, 409, nil)
		send(t, r, "", path+"/orders", map[string]string{"order": order}, []byte("<script>alert(1)</script>"), 415, nil)
		send(t, r, "", path+"/orders", map[string]string{"order": order}, make([]byte, 1<<20+1), 413, nil)
		send(t, r, "", path+"/orders", map[string]string{"order": order}, make([]byte, 3<<20), 413, nil)
		count(t, dir, 0)

		var o Order
		text := send(t, r, "", path+"/orders", map[string]string{"order": order}, picture(100, 60), 200, &o)
		if o.Status != Checking || o.Agreed || o.Paid != 0 || o.Code == "X" || !strings.Contains(o.Checks, "too small") || strings.ContainsAny(o.FileName, `/"`) || strings.Contains(text, "file_id") {
			t.Fatal(text)
		}
		who := `{"code":"` + strings.ToLower(o.Code) + `","phone":"+855 12-345-678"`
		call(t, r, "", "POST", path+"/track", `{"code":"`+o.Code+`","phone":"099999999"}`, 404, nil)
		call(t, r, "", "POST", path+"/track", who+`}`, 200, &o)
		call(t, r, "", "POST", path+"/proof", who+`}`, 404, nil)
		send(t, r, "", path+"/file", map[string]string{"code": o.Code, "phone": "099999999"}, picture(9, 9), 404, nil)
		send(t, r, "", path+"/file", map[string]string{"code": o.Code, "phone": "012345678"}, picture(1134, 709), 200, &o)
		if o.Checks != "" {
			t.Error(o.Checks)
		}
		count(t, dir, 1)

		admin := path + "/admin/orders"
		call(t, r, "ann", "GET", admin, "", 403, nil)
		call(t, r, "ann", "GET", admin+"/"+o.Code+"/file", "", 403, nil)
		if text := call(t, r, "boss", "GET", admin+"?q=012+345678", "", 200, nil); !strings.Contains(text, o.Code) {
			t.Error(text)
		}
		call(t, r, "boss", "PUT", admin+"/"+o.Code, `{"status":"printing"}`, 409, nil)
		call(t, r, "boss", "PUT", admin+"/"+o.Code, `{"status":"flying"}`, 400, nil)
		send(t, r, "ann", admin+"/"+o.Code+"/proof", nil, picture(9, 9), 403, nil)
		send(t, r, "boss", admin+"/"+o.Code+"/proof", nil, picture(9, 9), 200, &o)
		first := o.ProofID
		if ids, err := m.Files(t.Context()); err != nil || len(ids) != 2 || !slices.Contains(ids, first) {
			t.Error(ids, err)
		}
		say := func(proof string, yes bool, status int) {
			t.Helper()
			call(t, r, "", "POST", path+"/answer", fmt.Sprintf(`%s,"proof":%q,"price":%d,"yes":%t,"text":"bigger name"}`, who, proof, o.Price, yes), status, nil)
		}
		say(first, false, 200)
		say(first, true, 409)
		send(t, r, "boss", admin+"/"+o.Code+"/proof", nil, picture(8, 8), 200, &o)
		say(first, true, 409)
		count(t, dir, 2)
		if text := call(t, r, "", "POST", path+"/proof", who+`}`, 200, nil); !strings.HasPrefix(text, "\x89PNG") {
			t.Error("no preview")
		}
		say(o.ProofID, true, 200)
		send(t, r, "", path+"/file", map[string]string{"code": o.Code, "phone": "012345678"}, picture(9, 9), 409, nil)
		call(t, r, "boss", "PUT", admin+"/"+o.Code, `{"price":2500,"shop_note":"secret"}`, 200, &o)
		if o.Agreed || o.Status != Proof {
			t.Error("a new price keeps the old yes")
		}
		if text := call(t, r, "", "POST", path+"/track", who+`}`, 200, nil); strings.Contains(text, "secret") {
			t.Error(text)
		}
		say(o.ProofID, true, 200)
		for _, step := range []string{Printing, Finishing, Ready, Done} {
			call(t, r, "boss", "PUT", admin+"/"+o.Code, `{"status":"`+step+`","paid":2500}`, 200, nil)
		}
		count(t, dir, 2)
		if n, err := m.Clean(t.Context(), time.Hour); n != 0 || err != nil {
			t.Error(n, err)
		}
		if n, err := m.Clean(t.Context(), -time.Hour); n != 1 || err != nil {
			t.Error(n, err)
		}
		count(t, dir, 0)
		call(t, r, "boss", "GET", admin+"/"+o.Code+"/file", "", 404, nil)
		if got := strings.Join(told, " "); got != "new new proof new proof approved proof approved printing finishing ready done" {
			t.Error(got)
		}
	})
}

func TestPrice(t *testing.T) {
	m := New(Config{})
	if err := checkProducts(m.config.Products); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		job  Job
		want int64
	}{
		{Job{Product: "banners", W: 2000, H: 1000, Quantity: 1, Choices: "edge=rings"}, 1000},
		{Job{Product: "banners", W: 1000, H: 3000, Quantity: 1, Choices: "edge=pole"}, 1800},
		{Job{Product: "banners", W: 100, H: 100, Quantity: 1, Choices: "edge=cut"}, 500},
		{Job{Product: "banners", W: 2000, H: 1000, Quantity: 1, Choices: "edge=cut", Rush: true}, 1500},
		{Job{Product: "documents", W: 210, H: 297, Quantity: 2, Pages: 30, Choices: "color=color binding=staple"}, 2*30*15 + 50},
		{Job{Product: "cards", W: 90, H: 54, Quantity: 199, Choices: "sides=1 paper=matt corners=square"}, 199*8 + 200},
		{Job{Product: "cards", W: 90, H: 54, Quantity: 200, Choices: "sides=1 paper=matt corners=square"}, 200*6 + 200},
	} {
		if got, err := m.Price(x.job); err != nil || got.Total != x.want {
			t.Error(x.job, got, err)
		}
	}
	for _, job := range []Job{
		{Product: "none", Quantity: 1}, {Product: "cards", W: 91, H: 54, Quantity: 1, Choices: "sides=1 paper=matt corners=square"},
		{Product: "banners", W: 4000, H: 4000, Quantity: 1, Choices: "edge=cut"}, {Product: "banners", W: 9, H: 100, Quantity: 1, Choices: "edge=cut"},
		{Product: "banners", W: 2000, H: 1000, Quantity: 0, Choices: "edge=cut"}, {Product: "banners", W: 2000, H: 1000, Quantity: 1},
		{Product: "banners", W: 2000, H: 1000, Quantity: 1, Choices: "edge=cut free=yes"}, {Product: "documents", W: 210, H: 297, Quantity: 1, Choices: "color=black binding=none"},
	} {
		if price, err := m.Price(job); err == nil {
			t.Error("accepted: ", job, price)
		}
	}
	if err := checkProducts([]Product{{ID: "a", Name: "A", Sizes: []Size{{W: 1, H: 1}}, Prices: []Step{{1, -5}}}}); err == nil {
		t.Error("a price below 0 is accepted")
	}
}

func TestPDF(t *testing.T) {
	size, failing := [][2]float64{{96, 60}, {60, 96}}, false
	m := New(Config{Pages: func(context.Context, string) ([][2]float64, error) {
		if failing {
			return nil, io.EOF
		}
		return size, nil
	}})
	cards, _ := m.product("cards")
	documents, _ := m.product("documents")
	check := func(p Product, o Order, want string) {
		t.Helper()
		got, err := m.checkPDF(t.Context(), p, o, "")
		if text := strings.Join(append(got, fmt.Sprint(err)), " "); !strings.Contains(text, want) || want == "" && text != "<nil>" {
			t.Errorf("%q, want %q", text, want)
		}
	}
	card := Order{Job: Job{W: 90, H: 54}}
	check(cards, card, "")
	size = [][2]float64{{90, 54}}
	check(cards, card, "add 3 mm")
	size = [][2]float64{{210, 297}}
	check(cards, card, "210 x 297")
	check(documents, Order{Job: Job{W: 210, H: 297, Pages: 2}}, "has 1 pages")
	failing = true
	check(cards, card, "shop looks at it")
}

func eachDatabase(t *testing.T, test func(t *testing.T, db *sql.DB, dialect, prefix string)) {
	for name, dsn := range map[string]string{
		"sqlite":   filepath.Join(t.TempDir(), "test.db"),
		"postgres": env("DB_TEST_POSTGRES_DSN", "postgres://nzshare:nzshare@127.0.0.1:5432/nzshare?sslmode=disable"),
		"mysql":    env("DB_TEST_MYSQL_DSN", "nzshare:nzshare@tcp(127.0.0.1:3306)/nzshare?parseTime=true"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := dbconnector.Open(ctx, dbconnector.Config{Dialect: dbconnector.Dialect(name), DSN: dsn})
			if err != nil {
				if name == "sqlite" {
					t.Fatal(err)
				}
				t.Skip("no server: ", err)
			}
			prefix := fmt.Sprintf("nz_t%d_", time.Now().UnixNano()%1e10)
			t.Cleanup(func() {
				if _, err := db.DB.Exec("DROP TABLE IF EXISTS " + prefix + "orders"); err != nil {
					t.Error(err)
				}
				db.Close()
			})
			test(t, db.DB, name, prefix)
		})
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
