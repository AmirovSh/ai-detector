package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDetectUploadedFile(t *testing.T) {
	workbook := testWorkbook(t)
	for _, tc := range []struct {
		name, filename, expectedText string
		data                         []byte
		crossSite                    bool
		status                       int
		code                         string
	}{
		{"UTF-8 with BOM", "draft.TXT", "Текст для проверки.\nВторая строка.", []byte("\ufeffТекст для проверки.\nВторая строка."), false, 200, ""},
		{"Excel text", "draft.xlsx", "Первая строка\nСледующий лист", workbook, false, 200, ""},
		{"Word body and table", "draft.DOCX", "Первая строка\tвкладка\nперенос\nТекст в таблице", testWord(t), false, 200, ""},
		{"PowerPoint slide order", "draft.pptx", "Первый слайд\nтекст\nПодпись SmartArt\nНазвание графика\nСерия A\nКатегория 1\nКатегория 2\nСерия B\nВторой слайд", testPresentation(t), false, 200, ""},
		{"broken Word document", "broken.docx", "", []byte("not a document"), false, 400, "invalid_docx"},
		{"wrong Office format", "broken.pptx", "", workbook, false, 400, "invalid_pptx"},
		{"oversized presentation", "large.pptx", "", oversizedWorkbook(t), false, 413, "file_too_large"},
		{"blank", "empty.csv", "", []byte(" \r\n"), false, 400, "empty_file"},
		{"invalid UTF-8", "broken.txt", "", []byte{0xff}, false, 400, "invalid_text_encoding"},
		{"unsupported", "old.xls", "", workbook, false, 415, "unsupported_file"},
		{"broken workbook", "broken.xlsx", "", []byte("not a workbook"), false, 400, "invalid_xlsx"},
		{"oversized workbook", "large.xlsx", "", oversizedWorkbook(t), false, 413, "file_too_large"},
		{"cross-site", "draft.txt", "", []byte("Test content."), true, 403, "cross_origin_upload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			file, err := form.CreateFormFile("file", tc.filename)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write(tc.data); err != nil {
				t.Fatal(err)
			}
			if err := form.WriteField("model", "example-model"); err != nil {
				t.Fatal(err)
			}
			if err := form.WriteField("threshold", "0.05"); err != nil {
				t.Fatal(err)
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/detect", &body)
			req.Header.Set("Content-Type", form.FormDataContentType())
			if tc.crossSite {
				req.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			calls := 0
			tokenizer := &vllmTokenizer{
				model: "unused-default",
				post: func(_ context.Context, payload []byte) (int, []byte, error) {
					calls++
					var request struct{ Prompt, Model string }
					if err := json.Unmarshal(payload, &request); err != nil {
						t.Error(err)
					}
					if request.Prompt != tc.expectedText || request.Model != "example-model" {
						t.Errorf("tokenizer request = %+v, expected text %q", request, tc.expectedText)
					}
					return http.StatusOK, []byte(`{"tokens":[1,2,3,4,5]}`), nil
				},
			}
			resp := httptest.NewRecorder()
			serveDetector(tokenizer, detector{threshold: 0.01}, 100,
				map[string]struct{}{"example-model": {}}).ServeHTTP(resp, req)
			if resp.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", resp.Code, tc.status, resp.Body)
			}
			if tc.status == 200 {
				var result detectionResponse
				if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || result.Threshold != 0.05 || calls != 1 {
					t.Fatalf("result = %+v, tokenizer calls = %d, err = %v", result, calls, err)
				}
			} else {
				var result struct{ Code string }
				if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || result.Code != tc.code || calls != 0 {
					t.Fatalf("error code = %q, want %q, tokenizer calls = %d, err = %v", result.Code, tc.code, calls, err)
				}
			}
		})
	}
}

func oversizedWorkbook(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	book := zip.NewWriter(&data)
	if _, err := book.CreateRaw(&zip.FileHeader{
		Name: "xl/worksheets/sheet1.xml", Method: zip.Deflate, UncompressedSize64: 65 << 20,
	}); err != nil {
		t.Fatal(err)
	}
	if err := book.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func testWorkbook(t *testing.T) []byte {
	t.Helper()
	return testOfficePackage(t, map[string]string{
		"_rels/.rels":     `<Relationships><Relationship Type="urn:test/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml": `<workbook xmlns:r="urn:relationships"><sheets><sheet r:id="first"/><sheet r:id="second"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships>
			<Relationship Id="second" Type="urn:test/worksheet" Target="worksheets/sheet1.xml"/>
			<Relationship Id="first" Type="urn:test/worksheet" Target="/xl/worksheets/sheet2.xml"/>
			<Relationship Id="strings" Type="urn:test/sharedStrings" Target="sharedStrings.xml"/>
		</Relationships>`,
		"xl/sharedStrings.xml":     `<sst><si><r><t xml:space="preserve">Первая </t></r><r><t>строка</t></r></si><si><t>Неиспользуемый текст</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="inlineStr"><is><t>Следующий лист</t></is></c></row></sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": `<worksheet><sheetData><row><c><v>567</v></c><c t="s"><v>0</v></c></row></sheetData></worksheet>`,
	})
}

func testWord(t *testing.T) []byte {
	t.Helper()
	return testOfficePackage(t, map[string]string{
		"_rels/.rels": `<Relationships><Relationship Type="urn:test/officeDocument" Target="word/document.xml"/></Relationships>`,
		"word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>
			<w:p><w:pPr><w:tabs><w:tab w:val="left"/></w:tabs></w:pPr><w:r><w:t xml:space="preserve">Первая </w:t></w:r>
			<w:r><w:t>строка</w:t><w:tab/><w:t>вкладка</w:t><w:br/><w:t>перенос</w:t></w:r>
			<w:del><w:r><w:delText>Удалённый текст</w:delText></w:r></w:del></w:p>
			<w:p/>
			<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Текст в таблице</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
		</w:body></w:document>`,
		"word/header1.xml": `<w:hdr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:p><w:r><w:t>Колонтитул</w:t></w:r></w:p></w:hdr>`,
	})
}

func testPresentation(t *testing.T) []byte {
	t.Helper()
	return testOfficePackage(t, map[string]string{
		"_rels/.rels": `<Relationships><Relationship Type="urn:test/officeDocument" Target="ppt/presentation.xml"/></Relationships>`,
		"ppt/presentation.xml": `<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
			<p:sldIdLst><p:sldId id="257" r:id="rId2"/><p:sldId id="256" r:id="rId1"/></p:sldIdLst>
		</p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships>
			<Relationship Id="rId1" Type="urn:test/slide" Target="/ppt/slides/slide1.xml"/>
			<Relationship Id="rId2" Type="urn:test/slide" Target="slides/slide2.xml"/>
		</Relationships>`,
		"ppt/slides/slide1.xml": `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
			<p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>Второй слайд</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
		</p:sld>`,
		"ppt/slides/slide2.xml": `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
			xmlns:dgm="http://schemas.openxmlformats.org/drawingml/2006/diagram" xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
			<p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t xml:space="preserve">Первый </a:t></a:r><a:r><a:t>слайд</a:t></a:r><a:br/><a:r><a:t>текст</a:t></a:r></a:p></p:txBody></p:sp>
			<p:graphicFrame><a:graphic><a:graphicData><dgm:relIds r:dm="rIdDiagram"/></a:graphicData></a:graphic></p:graphicFrame>
			<p:graphicFrame><a:graphic><a:graphicData><c:chart r:id="rIdChart"/></a:graphicData></a:graphic></p:graphicFrame></p:spTree></p:cSld>
		</p:sld>`,
		"ppt/slides/_rels/slide2.xml.rels": `<Relationships>
			<Relationship Id="rIdDiagram" Type="urn:test/diagramData" Target="../diagrams/data1.xml"/>
			<Relationship Id="rIdChart" Type="urn:test/chart" Target="../charts/chart1.xml"/>
		</Relationships>`,
		"ppt/diagrams/data1.xml": `<dgm:dataModel xmlns:dgm="http://schemas.openxmlformats.org/drawingml/2006/diagram" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
			<dgm:ptLst><dgm:pt><dgm:t><a:p><a:r><a:t>Подпись SmartArt</a:t></a:r></a:p></dgm:t></dgm:pt>
			<dgm:pt type="pres"><dgm:t><a:p><a:r><a:t>Подпись SmartArt</a:t></a:r></a:p></dgm:t></dgm:pt></dgm:ptLst>
		</dgm:dataModel>`,
		"ppt/charts/chart1.xml": `<c:chartSpace xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><c:chart>
			<c:title><c:tx><c:rich><a:p><a:r><a:t>Название </a:t></a:r><a:r><a:t>графика</a:t></a:r></a:p></c:rich></c:tx></c:title>
			<c:plotArea><c:barChart><c:ser><c:tx><c:strRef><c:strCache><c:pt idx="0"><c:v>Серия A</c:v></c:pt></c:strCache></c:strRef></c:tx>
			<c:cat><c:strRef><c:strCache><c:pt idx="0"><c:v>Категория 1</c:v></c:pt><c:pt idx="1"><c:v>Категория 2</c:v></c:pt></c:strCache></c:strRef></c:cat>
			<c:val><c:numRef><c:numCache><c:pt idx="0"><c:v>27</c:v></c:pt></c:numCache></c:numRef></c:val></c:ser>
			<c:ser><c:tx><c:v>Серия B</c:v></c:tx>
			<c:cat><c:strRef><c:strCache><c:pt idx="0"><c:v>Категория 1</c:v></c:pt><c:pt idx="1"><c:v>Категория 2</c:v></c:pt></c:strCache></c:strRef></c:cat></c:ser></c:barChart></c:plotArea>
		</c:chart></c:chartSpace>`,
		"ppt/notesSlides/notesSlide1.xml": `<notes>Заметки докладчика</notes>`,
	})
}

func testOfficePackage(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var data bytes.Buffer
	book := zip.NewWriter(&data)
	for name, content := range parts {
		part, err := book.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := book.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
