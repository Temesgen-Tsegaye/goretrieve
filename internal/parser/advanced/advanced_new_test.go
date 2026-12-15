package advanced

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

func TestXLSXSkipsHiddenSheet(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	_ = book.SetCellValue("Sheet1", "A1", "Visible")
	_, _ = book.NewSheet("HiddenNotes")
	_ = book.SetCellValue("HiddenNotes", "A1", "secret draft")
	_ = book.SetSheetVisible("HiddenNotes", false)
	path := filepath.Join(t.TempDir(), "book.xlsx")
	if err := book.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	var all strings.Builder
	for _, b := range blocks {
		all.WriteString(b.Content)
		if b.Table != nil {
			for _, h := range b.Table.Headers {
				all.WriteString(h)
			}
			for _, row := range b.Table.Rows {
				all.WriteString(strings.Join(row, " "))
			}
		}
	}
	if strings.Contains(all.String(), "secret draft") {
		t.Errorf("hidden sheet leaked into output: %s", all.String())
	}
	if !strings.Contains(all.String(), "Visible") {
		t.Errorf("visible sheet missing: %s", all.String())
	}
}

func TestCSVWindows1252SemicolonRagged(t *testing.T) {
	// "Café" encoded as Windows-1252 (0xE9), semicolon-delimited, ragged row.
	csv := "Client;Contact;City;Credit limit;Since\r\n" +
		"Abyssinia Coffee Export;Liya Mengistu;Addis Ababa;2.500.000,00;12/03/2021\r\n" +
		"Rift Valley Flowers;\"Getachew; Abel\";Ziway;900.000,00;2022-07-01\r\n" +
		"Caf\xe9 Lalibela;Ruth;Dire Dawa;150.000,00;05/11/2025;extra_column\r\n"
	path := writeFile(t, "clients.csv", csv)
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if len(blocks) != 1 || blocks[0].Type != document.TypeTable {
		t.Fatalf("blocks = %+v", blocks)
	}
	tbl := blocks[0].Table
	if tbl == nil {
		t.Fatal("nil table")
	}
	if got := strings.Join(tbl.Headers, "|"); got != "Client|Contact|City|Credit limit|Since" {
		t.Errorf("headers = %q", got)
	}
	if len(tbl.Rows) != 3 {
		t.Fatalf("rows = %d, want 3: %+v", len(tbl.Rows), tbl.Rows)
	}
	if tbl.Rows[0][3] != "2.500.000,00" {
		t.Errorf("amount split incorrectly: %+v", tbl.Rows[0])
	}
	if tbl.Rows[1][1] != "Getachew; Abel" {
		t.Errorf("quoted semicolon cell = %q", tbl.Rows[1][1])
	}
	if tbl.Rows[2][0] != "Café Lalibela" {
		t.Errorf("cp1252 decode failed: %q", tbl.Rows[2][0])
	}
	if len(tbl.Rows[2]) != 6 || tbl.Rows[2][5] != "extra_column" {
		t.Errorf("ragged row not preserved: %+v", tbl.Rows[2])
	}
}

func TestHTMLIgnoresBoilerplateAndHidden(t *testing.T) {
	html := `<html><head><style>.x{color:red}</style><script>var tracking="ignore me";</script></head>` +
		`<body><nav>Home | Services | Careers</nav><h1>About Zagwe Freight</h1>` +
		`<p>Founded in 2016.</p><div style="display:none">draft: 45 trucks</div>` +
		`<div hidden>secret note</div><p>Our fleet has <b>30+</b> trucks.</p><footer>Cookie settings</footer></body></html>`
	path := writeFile(t, "page.html", html)
	_, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	var all []string
	for _, b := range blocks {
		all = append(all, b.Content)
	}
	joined := strings.Join(all, "\n")
	for _, bad := range []string{"Home | Services", "draft: 45 trucks", "secret note", "Cookie settings", "ignore me", "color:red"} {
		if strings.Contains(joined, bad) {
			t.Errorf("output contains skipped content %q:\n%s", bad, joined)
		}
	}
	for _, want := range []string{"About Zagwe Freight", "Founded in 2016.", "Our fleet has 30+ trucks."} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q:\n%s", want, joined)
		}
	}
}

func TestEMLBodyAndCSVAttachment(t *testing.T) {
	eml := "From: Hanna <hanna@example.com>\r\n" +
		"To: Yonas <yonas@example.com>\r\n" +
		"Subject: RE: coffee delay SH-2001\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"BOUND\"\r\n\r\n" +
		"--BOUND\r\n" +
		"Content-Type: text/plain; charset=\"utf-8\"\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"Penalty is 6% on ETB 120,000 =3D ETB 7,200.\r\n" +
		"--BOUND\r\n" +
		"Content-Type: text/csv; charset=\"utf-8\"\r\n" +
		"Content-Disposition: attachment; filename=\"penalty_calc.csv\"\r\n\r\n" +
		"item,etb\r\nfee,120000\r\npenalty,7200\r\n" +
		"--BOUND--\r\n"
	path := writeFile(t, "msg.eml", eml)
	meta, blocks := parseAdv(t, New(parser.LimitsConfig{}), path)
	if meta.Engine != "advanced" || meta.ParseFormat != "structured" {
		t.Fatalf("meta = %+v", meta)
	}
	var body string
	var attachment *document.TableData
	for _, b := range blocks {
		if b.Type == document.TypeTable && b.Table != nil {
			attachment = b.Table
		} else {
			body += b.Content + "\n"
		}
	}
	if !strings.Contains(body, "Penalty is 6% on ETB 120,000 = ETB 7,200.") {
		t.Errorf("decoded body missing: %q", body)
	}
	if attachment == nil || len(attachment.Rows) != 2 || strings.Join(attachment.Rows[1], ",") != "penalty,7200" {
		t.Errorf("attachment table = %+v", attachment)
	}
}
