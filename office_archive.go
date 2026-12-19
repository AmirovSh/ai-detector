package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"path"
	"strings"
)

type officeArchive map[string]*zip.File

type officeRelationship struct {
	ID     string `xml:"Id,attr"`
	Type   string `xml:"Type,attr"`
	Target string `xml:"Target,attr"`
	Mode   string `xml:"TargetMode,attr"`
}

func openOfficeArchive(data []byte) (officeArchive, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	const maxExpanded = 64 << 20
	if len(archive.File) > 4096 {
		return nil, errFileTooLarge
	}
	files := make(officeArchive, len(archive.File))
	var expanded uint64
	for _, part := range archive.File {
		if part.UncompressedSize64 > maxExpanded-expanded {
			return nil, errFileTooLarge
		}
		expanded += part.UncompressedSize64
		if files[part.Name] != nil {
			return nil, errors.New("duplicate Office package part")
		}
		files[part.Name] = part
	}
	return files, nil
}

func (a officeArchive) documentPart() (string, error) {
	rels, err := a.relationships("_rels/.rels")
	if err != nil {
		return "", err
	}
	for _, rel := range rels {
		if strings.HasSuffix(rel.Type, "/officeDocument") {
			if name := rel.partPath("."); name != "" {
				return name, nil
			}
			break
		}
	}
	return "", errors.New("missing main Office part")
}

func (a officeArchive) partRelationships(name string) ([]officeRelationship, error) {
	return a.relationships(path.Join(path.Dir(name), "_rels", path.Base(name)+".rels"))
}

func (r officeRelationship) partPath(directory string) string {
	target, err := url.Parse(r.Target)
	if err != nil || r.Mode != "" && r.Mode != "Internal" || target.IsAbs() || target.Host != "" || target.Path == "" {
		return ""
	}
	if strings.HasPrefix(target.Path, "/") {
		return strings.TrimPrefix(path.Clean(target.Path), "/")
	}
	return path.Join(directory, target.Path)
}

func (a officeArchive) relationships(name string) ([]officeRelationship, error) {
	var data struct {
		XMLName xml.Name             `xml:"Relationships"`
		Entries []officeRelationship `xml:"Relationship"`
	}
	err := a.readXML(name, func(d *xml.Decoder) error { return d.Decode(&data) })
	return data.Entries, err
}

func (a officeArchive) readXML(name string, read func(*xml.Decoder) error) error {
	part := a[name]
	if part == nil {
		return errors.New("missing Office package part")
	}
	file, err := part.Open()
	if err != nil {
		return err
	}
	defer file.Close()
	d := xml.NewDecoder(file)
	if err := read(d); err != nil {
		return err
	}
	for {
		_, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (a officeArchive) readElements(name, element string, read func(*xml.Decoder, xml.StartElement) error) error {
	return a.readXML(name, func(d *xml.Decoder) error {
		for {
			token, err := d.Token()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if start, ok := token.(xml.StartElement); ok && start.Name.Local == element {
				if err := read(d, start); err != nil {
					return err
				}
			}
		}
	})
}

func appendOfficeLine(out *strings.Builder, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if out.Len() != 0 {
		out.WriteByte('\n')
	}
	if out.Len()+len(text) > maxUploadSize {
		return errFileTooLarge
	}
	out.WriteString(text)
	return nil
}
