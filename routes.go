package printapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// mount [Private]: adds the routes.
func (m *Module) mount(r *gin.RouterGroup) {
	c := m.config
	r.GET("/products", m.handleProducts)
	r.POST("/price", m.handlePrice)
	r.POST("/orders", c.UploadLimit, m.handleOpen)
	r.POST("/file", c.UploadLimit, m.handleFile)
	r.POST("/track", c.Limit, m.handleTrack)
	r.POST("/proof", c.Limit, m.handleProof)
	r.POST("/answer", c.Limit, m.handleReply)
	if c.Admin != nil {
		admin := r.Group("/admin/orders", c.Admin)
		admin.GET("", m.handleOrders)
		admin.PUT("/:code", m.handleChange)
		admin.POST("/:code/proof", m.handleSetProof)
		admin.GET("/:code/file", m.handleDownload)
		admin.GET("/:code/proof", m.handleDownload)
	}
}

// answer [Private]: writes the value, or the error.
func (m *Module) answer(c *gin.Context, value any, err error) {
	c.Header("Cache-Control", "no-store")
	var refused *Error
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &refused):
		c.JSON(refused.Status, gin.H{"error": refused.Message})
	case errors.As(err, &tooBig):
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "the file is too big, " + strconv.FormatInt(m.config.MaxSize>>20, 10) + " MB at most"})
	case err != nil:
		m.config.Logger.Error("print-api: "+c.Request.Method+" "+c.FullPath(), "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "something went wrong, try again"})
	default:
		c.JSON(http.StatusOK, value)
	}
}

// forCustomer [Private]: hides the note of the shop and adds the buttons.
func (m *Module) forCustomer(c *gin.Context, o Order, err error) Order {
	o.ShopNote = ""
	if err == nil && m.config.Links != nil {
		o.Links = m.config.Links(c.Request.Context(), o)
	}
	return o
}

// body [Private]: reads the JSON body, or answers 400.
func body(c *gin.Context, into any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(into); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
		return false
	}
	return true
}

// upload [Private]: reads a form with a file; the file can be missing.
func (m *Module) upload(c *gin.Context, use func(file io.Reader, name string) (Order, error)) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, m.config.MaxSize+1<<20)
	if err := c.Request.ParseMultipartForm(4 << 20); err != nil {
		var tooBig *http.MaxBytesError
		if !errors.As(err, &tooBig) {
			err = bad("send a form with the file")
		}
		m.answer(c, nil, err)
		return
	}
	defer c.Request.MultipartForm.RemoveAll()
	var file io.Reader
	name := ""
	if content, head, err := c.Request.FormFile("file"); err == nil && head.Size > 0 {
		defer content.Close()
		file, name = content, head.Filename
	}
	o, err := use(file, name)
	if c.Param("code") == "" {
		o = m.forCustomer(c, o, err)
	}
	m.answer(c, o, err)
}

// send [Private]: sends a saved file; only PDF, JPEG and PNG are ever saved.
func (m *Module) send(c *gin.Context, id, kind, name string) {
	content, err := m.open(c.Request.Context(), id)
	if err != nil {
		m.answer(c, nil, err)
		return
	}
	defer content.Close()
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Type", kind)
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, content)
}

// handleProducts [Route]: GET /api/print/products
func (m *Module) handleProducts(c *gin.Context) {
	m.answer(c, gin.H{"products": m.config.Products, "currency": m.config.Currency, "rush_percent": m.config.RushPercent, "max_size": m.config.MaxSize}, nil)
}

// handlePrice [Route]: POST /api/print/price
func (m *Module) handlePrice(c *gin.Context) {
	var job Job
	if body(c, &job) {
		price, err := m.Price(job)
		m.answer(c, price, err)
	}
}

// handleOpen [Route]: POST /api/print/orders
func (m *Module) handleOpen(c *gin.Context) {
	m.upload(c, func(file io.Reader, name string) (Order, error) {
		var in Order
		if err := json.Unmarshal([]byte(c.Request.FormValue("order")), &in); err != nil {
			return in, bad("invalid JSON in the field order")
		}
		return m.Open(c.Request.Context(), in, in.Price, file, name)
	})
}

// handleFile [Route]: POST /api/print/file
func (m *Module) handleFile(c *gin.Context) {
	m.upload(c, func(file io.Reader, name string) (Order, error) {
		o, err := m.Track(c.Request.Context(), c.Request.FormValue("code"), c.Request.FormValue("phone"))
		if err == nil && file == nil {
			err = bad("choose a file")
		}
		if err != nil {
			return Order{}, err
		}
		return m.SetFile(c.Request.Context(), o.Code, file, name)
	})
}

// handleTrack [Route]: POST /api/print/track
func (m *Module) handleTrack(c *gin.Context) {
	var in struct{ Code, Phone string }
	if body(c, &in) {
		o, err := m.Track(c.Request.Context(), in.Code, in.Phone)
		m.answer(c, m.forCustomer(c, o, err), err)
	}
}

// handleProof [Route]: POST /api/print/proof
func (m *Module) handleProof(c *gin.Context) {
	var in struct{ Code, Phone string }
	if !body(c, &in) {
		return
	}
	o, err := m.Track(c.Request.Context(), in.Code, in.Phone)
	if err != nil {
		m.answer(c, nil, err)
		return
	}
	m.send(c, o.ProofID, o.ProofType, "preview-"+o.Code)
}

// handleReply [Route]: POST /api/print/answer
func (m *Module) handleReply(c *gin.Context) {
	var in struct {
		Code, Phone, Proof, Text string
		Price                    int64
		Yes                      bool
	}
	if !body(c, &in) {
		return
	}
	o, err := m.Track(c.Request.Context(), in.Code, in.Phone)
	if err == nil {
		o, err = m.Reply(c.Request.Context(), o.Code, in.Proof, in.Price, in.Yes, in.Text)
	}
	m.answer(c, m.forCustomer(c, o, err), err)
}

// handleOrders [Route]: GET /api/print/admin/orders?status=&q=&page=1
func (m *Module) handleOrders(c *gin.Context) {
	page, _ := strconv.Atoi(c.Query("page"))
	orders, err := m.Orders(c.Request.Context(), c.Query("status"), c.Query("q"), page)
	m.answer(c, orders, err)
}

// handleChange [Route]: PUT /api/print/admin/orders/:code
func (m *Module) handleChange(c *gin.Context) {
	var in struct {
		Status, Due, Message *string
		ShopNote             *string `json:"shop_note"`
		Price, Paid          *int64
		Agreed               *bool // true: the customer said yes in the shop or by phone
	}
	if !body(c, &in) {
		return
	}
	o, err := m.Change(c.Request.Context(), c.Param("code"), func(o *Order) error {
		for _, pair := range [][2]*string{{in.Status, &o.Status}, {in.Due, &o.Due}, {in.Message, &o.Message}, {in.ShopNote, &o.ShopNote}} {
			if pair[0] != nil {
				*pair[1] = *pair[0]
			}
		}
		if in.Price != nil {
			o.Price = *in.Price
		}
		if in.Paid != nil {
			o.Paid = *in.Paid
		}
		if in.Agreed != nil {
			o.Agreed = *in.Agreed
		}
		return nil
	})
	m.answer(c, o, err)
}

// handleSetProof [Route]: POST /api/print/admin/orders/:code/proof
func (m *Module) handleSetProof(c *gin.Context) {
	m.upload(c, func(file io.Reader, _ string) (Order, error) {
		if file == nil {
			return Order{}, bad("choose a file")
		}
		return m.SetProof(c.Request.Context(), c.Param("code"), file)
	})
}

// handleDownload [Route]: GET /api/print/admin/orders/:code/file and /proof
func (m *Module) handleDownload(c *gin.Context) {
	o, err := m.Order(c.Request.Context(), c.Param("code"))
	if err != nil {
		m.answer(c, nil, err)
		return
	}
	if strings.HasSuffix(c.FullPath(), "/proof") {
		m.send(c, o.ProofID, o.ProofType, "preview-"+o.Code)
		return
	}
	m.send(c, o.FileID, o.FileType, o.Code+"-"+o.FileName)
}
