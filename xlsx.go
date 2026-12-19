package main

import (
	"encoding/xml"
	"errors"
	"path"
	"strconv"
	"strings"
)

type excelString struct {
	Text string   `xml:"t"`
	Runs []string `xml:"r>t"`
}

func (s excelString) value() string {
	return s.Text + strings.Join(s.Runs, "")
}

func readExcelText(data []byte) (string, error) {
	files, err := openOfficeArchive(data)
	if err != nil {
		return "", err
	}
	workbookPath, err := files.documentPart()
	if err != nil {
		return "", err
	}
	var workbook struct {
		XMLName xml.Name `xml:"workbook"`
		Sheets  []struct {
			ID string `xml:"id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := files.readXML(workbookPath, func(d *xml.Decoder) error { return d.Decode(&workbook) }); err != nil {
		return "", err
	}
	workbookDir := path.Dir(workbookPath)
	rels, err := files.partRelationships(workbookPath)
	if err != nil {
		return "", err
	}
	byID := make(map[string]officeRelationship, len(rels))
	var shared []string
	hasSharedStrings := false
	for _, rel := range rels {
		if _, exists := byID[rel.ID]; exists {
			return "", errors.New("duplicate workbook relationship")
		}
		byID[rel.ID] = rel
		if strings.HasSuffix(rel.Type, "/sharedStrings") {
			if hasSharedStrings {
				return "", errors.New("multiple shared string tables")
			}
			hasSharedStrings = true
			err := files.readElements(rel.partPath(workbookDir), "si", func(d *xml.Decoder, el xml.StartElement) error {
				var item excelString
				if err := d.DecodeElement(&item, &el); err != nil {
					return err
				}
				shared = append(shared, item.value())
				return nil
			})
			if err != nil {
				return "", err
			}
		}
	}
	var extracted strings.Builder
	readSheets := make(map[string]struct{}, len(workbook.Sheets))
	for _, sheet := range workbook.Sheets {
		rel, ok := byID[sheet.ID]
		if !ok {
			return "", errors.New("missing sheet relationship")
		}
		if !strings.HasSuffix(rel.Type, "/worksheet") {
			continue
		}
		sheetPath := rel.partPath(workbookDir)
		if _, exists := readSheets[sheetPath]; exists {
			return "", errors.New("duplicate worksheet reference")
		}
		readSheets[sheetPath] = struct{}{}
		err := files.readElements(sheetPath, "c", func(d *xml.Decoder, el xml.StartElement) error {
			var cell struct {
				Type   string      `xml:"t,attr"`
				Value  string      `xml:"v"`
				Inline excelString `xml:"is"`
			}
			if err := d.DecodeElement(&cell, &el); err != nil {
				return err
			}
			var text string
			switch cell.Type {
			case "inlineStr":
				text = cell.Inline.value()
			case "str":
				text = cell.Value
			case "s":
				index, err := strconv.Atoi(strings.TrimSpace(cell.Value))
				if err != nil || index < 0 || index >= len(shared) {
					return errors.New("invalid shared string index")
				}
				text = shared[index]
			}
			return appendOfficeLine(&extracted, text)
		})
		if err != nil {
			return "", err
		}
	}
	return extracted.String(), nil
}
