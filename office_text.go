package main

import (
	"encoding/xml"
	"errors"
	"path"
	"strings"
)

type officeNamespaces struct{ transitional, strict string }

func (n officeNamespaces) matches(name string) bool {
	return name == n.transitional || name == n.strict
}

const openXML = "http://schemas.openxmlformats.org/"
const strictOpenXML = "http://purl.oclc.org/ooxml/"

var (
	wordNamespaces         = officeNamespaces{openXML + "wordprocessingml/2006/main", strictOpenXML + "wordprocessingml/main"}
	presentationNamespaces = officeNamespaces{openXML + "presentationml/2006/main", strictOpenXML + "presentationml/main"}
	drawingNamespaces      = officeNamespaces{openXML + "drawingml/2006/main", strictOpenXML + "drawingml/main"}
	relationshipNamespaces = officeNamespaces{openXML + "officeDocument/2006/relationships", strictOpenXML + "officeDocument/relationships"}
)

func readWordText(data []byte) (string, error) {
	files, err := openOfficeArchive(data)
	if err != nil {
		return "", err
	}
	name, err := files.documentPart()
	if err != nil {
		return "", err
	}
	var out strings.Builder
	if err := files.appendBodyText(name, "body", wordNamespaces, wordNamespaces, &out, nil); err != nil {
		return "", err
	}
	return out.String(), nil
}

func readPowerPointText(data []byte) (string, error) {
	files, err := openOfficeArchive(data)
	if err != nil {
		return "", err
	}
	name, err := files.documentPart()
	if err != nil {
		return "", err
	}
	var presentation struct {
		XMLName xml.Name `xml:"presentation"`
		Slides  []struct {
			Attributes []xml.Attr `xml:",any,attr"`
		} `xml:"sldIdLst>sldId"`
	}
	if err := files.readXML(name, func(d *xml.Decoder) error { return d.Decode(&presentation) }); err != nil {
		return "", err
	}
	if !presentationNamespaces.matches(presentation.XMLName.Space) {
		return "", errors.New("invalid presentation namespace")
	}
	if len(presentation.Slides) == 0 {
		return "", nil
	}
	rels, err := files.partRelationships(name)
	if err != nil {
		return "", err
	}
	slidePaths := make(map[string]string, len(rels))
	for _, rel := range rels {
		if strings.HasSuffix(rel.Type, "/slide") {
			if _, exists := slidePaths[rel.ID]; exists || rel.ID == "" {
				return "", errors.New("invalid slide relationship ID")
			}
			slidePaths[rel.ID] = rel.partPath(path.Dir(name))
		}
	}
	var out strings.Builder
	readSlides := make(map[string]bool)
	linkedText := make(map[string]string)
	for _, slide := range presentation.Slides {
		var id string
		for _, attr := range slide.Attributes {
			if attr.Name.Local == "id" && relationshipNamespaces.matches(attr.Name.Space) {
				id = attr.Value
				break
			}
		}
		slideName := slidePaths[id]
		if slideName == "" || readSlides[slideName] {
			return "", errors.New("missing or duplicate slide part")
		}
		readSlides[slideName] = true
		if err := files.appendBodyText(slideName, "cSld", presentationNamespaces, drawingNamespaces, &out,
			files.slideLinks(slideName, linkedText, &out)); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}

func (a officeArchive) appendBodyText(part, body string, containerNS, textNS officeNamespaces, out *strings.Builder, linked func(xml.StartElement) error) error {
	found := false
	err := a.readElements(part, body, func(d *xml.Decoder, element xml.StartElement) error {
		if !containerNS.matches(element.Name.Space) {
			return nil
		}
		if found {
			return errors.New("duplicate document body")
		}
		found = true
		return appendOfficeParagraphs(d, textNS, out, linked)
	})
	if err != nil {
		return err
	}
	if !found {
		return errors.New("missing document body")
	}
	return nil
}

func appendOfficeParagraphs(d *xml.Decoder, namespaces officeNamespaces, out *strings.Builder, linked func(xml.StartElement) error) error {
	var paragraph strings.Builder
	flush := func() error {
		err := appendOfficeLine(out, paragraph.String())
		paragraph.Reset()
		return err
	}
	paragraphs, depth := 0, 1
	for depth > 0 {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch element := token.(type) {
		case xml.StartElement:
			depth++
			if !namespaces.matches(element.Name.Space) {
				if linked != nil {
					if err := linked(element); err != nil {
						return err
					}
				}
				continue
			}
			switch element.Name.Local {
			case "del", "moveFrom", "pPr", "rPr":
				if err := d.Skip(); err != nil {
					return err
				}
				depth--
			case "p":
				if err := flush(); err != nil {
					return err
				}
				paragraphs++
			case "t", "br", "cr", "tab", "noBreakHyphen":
				if paragraphs == 0 {
					continue
				}
				switch element.Name.Local {
				case "t":
					var text string
					if err := d.DecodeElement(&text, &element); err != nil {
						return err
					}
					depth--
					if paragraph.Len()+len(text) > maxUploadSize {
						return errFileTooLarge
					}
					paragraph.WriteString(text)
				case "br", "cr":
					paragraph.WriteByte('\n')
				case "tab":
					paragraph.WriteByte('\t')
				case "noBreakHyphen":
					paragraph.WriteRune('\u2011')
				}
				if paragraph.Len() > maxUploadSize {
					return errFileTooLarge
				}
			}
		case xml.EndElement:
			depth--
			if element.Name.Local == "p" && namespaces.matches(element.Name.Space) {
				paragraphs--
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
