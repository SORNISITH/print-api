# print-api: Orders for a print shop

**[Example](https://sornisith.github.io/example/print-api)**

Customers choose a product, see the price, send a file and say yes to the preview before you print. It checks if the file is big enough and has the right size. Works with SQLite, PostgreSQL and MySQL.

## Configuration

```go
prints := printapi.New(printapi.Config{
	Router: r, DB: db.DB, Dialect: string(db.Dialect), Admin: perms.Require("print", "manage"),
	UI: printui.New(printui.Config{}), // pages on /print
})
err := prints.Init()
```

```bash
sudo apt install poppler-utils # reads the size of PDF pages
```

### Config

| Field | Type | Default |
| --- | --- | --- |
| `DB` | `*sql.DB` | required |
| `Router` | `gin.IRouter` | none = no routes |
| `Dialect` | `string` | `"sqlite"`, `"postgres"`, `"mysql"` |
| `Table` | `string` | `"nz_print_orders"` |
| `Prefix` | `string` | `"/api/print"` |
| `Products` | `[]Product` | `printapi.DefaultProducts()`, example prices |
| `Currency` | `string` | `"USD"`, prices in cents; `"KHR"` in riel |
| `RushPercent` | `int64` | `50`; `-1` = no urgent orders |
| `RushDays` | `int` | `1` |
| `Store` | `fileapi.Store` | `fileapi.Disk{Dir: "./uploads/print"}`, `fileapi.S3FromEnv()` |
| `MaxSize` | `int64` | `50 << 20` bytes for one file |
| `Pages` | `PageReader` | `printapi.Poppler` |
| `TimeZone` | `*time.Location` | `time.Local` |
| `Check` | `func(order *Order) error` | none; the error is shown to the customer |
| `OnChange` | `func(ctx, order Order)` | none; send an SMS or a Telegram message |
| `Links` | `func(ctx, order Order) []Link` | none; buttons for the customer: pay, Telegram |
| `Limit` | `gin.HandlerFunc` | `guardapi.Limit(20, 20)` |
| `UploadLimit` | `gin.HandlerFunc` | `guardapi.Limit(2, 6)`, orders and files |
| `Admin` | `gin.HandlerFunc` | none = no admin routes |
| `UI` | `Frontend` | none = no pages |
| `Logger` | `*slog.Logger` | `slog.Default()` |

## Custom

```go
printapi.Config{Products: []printapi.Product{{
	ID: "banners", Name: "Banners", Unit: printapi.Area, // Piece, Page or Area (square meter)
	Sizes:  []printapi.Size{{W: 2000, H: 1000}}, // mm
	Max:    [2]int64{10_000, 3_000},             // customers can type a size
	Prices: []printapi.Step{{From: 1, Each: 500}, {From: 10, Each: 400}},
	Setup:  200, Minimum: 500, DPI: 72, Days: 2,
	Options: []printapi.Option{{ID: "edge", Name: "Edge", Choices: []printapi.Choice{{ID: "cut", Name: "Only cut"}, {ID: "rings", Name: "Metal rings", Once: 100}}}},
}}}
```

```go
jobs.Every("clean print files", 24*time.Hour, func(ctx context.Context) error {
	_, err := prints.Clean(ctx, 60*24*time.Hour) // files of finished orders, they can be private
	return err
})
```

## API

- `printapi.New(config Config) *Module`, `(m *Module) Init() error`
- `Price(job Job) (Price, error)`, `Open(ctx, Order, seenPrice, file io.Reader, fileName) (Order, error)`
- `Order(ctx, code)`, `Orders(ctx, status, search, page)`, `Track(ctx, code, phone)`
- `SetFile(ctx, code, file, name)`, `SetProof(ctx, code, file)`, `Reply(ctx, code, proof, price, yes, text)`
- `Change(ctx, code, func(o *Order) error) (Order, error)`, `Clean(ctx, age) (int, error)`, `Files(ctx) ([]string, error)`
- `printapi.DefaultProducts()`, `printapi.Steps()`, `printapi.Poppler`

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `GET` | `/api/print/products` | products, currency, rush percent |
| `POST` | `/api/print/price` `{"product": "cards", "w": 90, "h": 54, "quantity": 200, "pages": 0, "choices": "sides=1 paper=matt corners=square", "rush": false}` | `{"total": 1400, "due": "2026-12-31", "summary": ""}` |
| `POST` | `/api/print/orders` form: `order` (JSON with `name`, `phone`, `price`), `file` | order; `409` other price; `413` `415` wrong file |
| `POST` | `/api/print/track` `/proof` `{"code": "", "phone": ""}` | order / preview file |
| `POST` | `/api/print/file` form: `code`, `phone`, `file` | order |
| `POST` | `/api/print/answer` `{"code": "", "phone": "", "proof": "", "price": 1400, "yes": true, "text": ""}` | order; `409` other preview or price |
| `GET` | `/api/print/admin/orders?status=&q=&page=` | orders, most urgent first |
| `PUT` | `/api/print/admin/orders/:code` `{"status": "", "price": 0, "paid": 0, "due": "", "message": "", "shop_note": "", "agreed": true}` | order; `409` no yes yet |
| `POST` `GET` | `/api/print/admin/orders/:code/proof` | order / preview |
| `GET` | `/api/print/admin/orders/:code/file` | file of the customer |

## Steps

| Step | Next |
| --- | --- |
| `new` | shop sends a preview: `proof` |
| `proof` | customer says yes: `approved`, or asks for a change: `new` |
| `approved` | `printing` `finishing` `ready` `done` |

- A new preview or price before printing needs a new yes.
- `agreed: true` from the shop: the customer said yes at the counter.

## Limits

- The prices are examples.
- It checks size, pages and dots per inch, not colors (CMYK), fonts or small pictures inside a PDF.
- No online payment: write the money in `paid`.
- Files are not checked for viruses.
- An app with a body limit must let `/api/print/*` pass, it has its own limit.
