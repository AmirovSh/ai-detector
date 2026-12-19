package main

import (
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strings"
)

var (
	diagramNamespaces = officeNamespaces{openXML + "drawingml/2006/diagram", strictOpenXML + "drawingml/diagram"}
	chartNamespaces   = officeNamespaces{openXML + "drawingml/2006/chart", strictOpenXML + "drawingml/chart"}
)

func (a officeArchive) slideLinks(slide string, cache map[string]string, out *strings.Builder) func(xml.StartElement) error {
	var relationships map[string]officeRelationship
	return func(element xml.StartElement) error {
		var kind, attribute string
		var extract func(string) (string, error)
		switch {
		case element.Name.Local == "relIds" && diagramNamespaces.matches(element.Name.Space):
			kind, attribute, extract = "diagramData", "dm", a.readSmartArtText
		case element.Name.Local == "chart" && chartNamespaces.matches(element.Name.Space):
			kind, attribute, extract = "chart", "id", a.readChartText
		default:
			return nil
		}
		if relationships == nil {
			rels, err := a.partRelationships(slide)
			if err != nil {
				return err
			}
			relationships = make(map[string]officeRelationship, len(rels))
			for _, rel := range rels {
				relationships[rel.ID] = rel
			}
		}
		var id string
		for _, attr := range element.Attr {
			if attr.Name.Local == attribute && relationshipNamespaces.matches(attr.Name.Space) {
				id = attr.Value
				break
			}
		}
		rel, exists := relationships[id]
		target := rel.partPath(path.Dir(slide))
		if !exists || !strings.HasSuffix(rel.Type, "/"+kind) || target == "" {
			return errors.New("missing linked presentation part")
		}
		cacheKey := kind + ":" + target
		text, cached := cache[cacheKey]
		if !cached {
			var err error
			text, err = extract(target)
			if err != nil {
				return err
			}
			cache[cacheKey] = text
		}
		return appendOfficeLine(out, text)
	}
}

func (a officeArchive) readSmartArtText(part string) (string, error) {
	var out strings.Builder
	err := a.readElements(part, "pt", func(d *xml.Decoder, element xml.StartElement) error {
		if !diagramNamespaces.matches(element.Name.Space) {
			return nil
		}
		for _, attr := range element.Attr {
			if attr.Name.Local == "type" && attr.Value != "" && attr.Value != "node" && attr.Value != "asst" {
				return d.Skip()
			}
		}
		return appendOfficeParagraphs(d, drawingNamespaces, &out, nil)
	})
	return out.String(), err
}

// Chart text includes the stored titles, textual series names and category labels.
// Numeric data is excluded and a shared category axis is included once.
func (a officeArchive) readChartText(part string) (string, error) {
	var out strings.Builder
	categories := make(map[string]bool)
	err := a.readXML(part, func(d *xml.Decoder) error {
		for {
			token, err := d.Token()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			el, ok := token.(xml.StartElement)
			if !ok || !chartNamespaces.matches(el.Name.Space) || (el.Name.Local != "tx" && el.Name.Local != "cat") {
				continue
			}
			text, err := readChartLabel(d)
			if err != nil {
				return err
			}
			if el.Name.Local == "cat" {
				if categories[text] {
					continue
				}
				categories[text] = true
			}
			if err := appendOfficeLine(&out, text); err != nil {
				return err
			}
		}
	})
	return out.String(), err
}

func readChartLabel(d *xml.Decoder) (string, error) {
	var out strings.Builder
	for depth := 1; depth > 0; {
		token, err := d.Token()
		if err != nil {
			return "", err
		}
		switch el := token.(type) {
		case xml.StartElement:
			depth++
			if !chartNamespaces.matches(el.Name.Space) {
				continue
			}
			switch el.Name.Local {
			case "numRef", "numLit", "numCache":
				if err := d.Skip(); err != nil {
					return "", err
				}
				depth--
			case "rich":
				if err := appendOfficeParagraphs(d, drawingNamespaces, &out, nil); err != nil {
					return "", err
				}
				depth--
			case "v":
				var value string
				if err := d.DecodeElement(&value, &el); err != nil {
					return "", err
				}
				depth--
				if err := appendOfficeLine(&out, value); err != nil {
					return "", err
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return out.String(), nil
}
