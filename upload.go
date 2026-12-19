package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxUploadSize = 16 << 20

var (
	uploadOrigins   http.CrossOriginProtection
	errFileTooLarge = errors.New("file exceeds the upload limits")
)

func readUpload(w http.ResponseWriter, r *http.Request) (request detectionRequest, ok bool) {
	if err := uploadOrigins.Check(r); err != nil {
		writeError(w, http.StatusForbidden, "cross_origin_upload", "Upload files from the detector's own origin.")
		return request, false
	}
	const maxBodySize = maxUploadSize + 64<<10
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if err := r.ParseMultipartForm(maxBodySize); err != nil {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", errFileTooLarge.Error())
		} else {
			writeError(w, http.StatusBadRequest, "invalid_upload", "Expected a multipart form with one file.")
		}
		return request, false
	}
	form := r.MultipartForm
	defer form.RemoveAll()
	files := form.File["file"]
	if len(form.File) != 1 || len(files) != 1 {
		writeError(w, http.StatusBadRequest, "invalid_upload", "Upload exactly one file in the file field.")
		return request, false
	}
	for name, values := range form.Value {
		if (name != "threshold" && name != "model") || len(values) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_upload", "Use one file and optional model and threshold fields.")
			return request, false
		}
	}
	if field := form.Value["model"]; len(field) == 1 {
		request.Model = &field[0]
	}
	if field := form.Value["threshold"]; len(field) == 1 {
		threshold, err := strconv.ParseFloat(field[0], 64)
		if err != nil || !validThreshold(threshold) {
			writeError(w, http.StatusBadRequest, "invalid_threshold", "Threshold must be greater than 0 and less than 1.")
			return request, false
		}
		request.Threshold = &threshold
	}
	if files[0].Size > maxUploadSize {
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", errFileTooLarge.Error())
		return request, false
	}
	file, err := files[0].Open()
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_file", "Unable to read the file.")
		return request, false
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_file", "Unable to read the file.")
		return request, false
	}

	var text string
	extension := strings.ToLower(path.Ext(files[0].Filename))
	switch extension {
	case ".txt", ".md", ".csv", ".tsv", ".log", ".json", ".xml", ".yaml", ".yml":
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			writeError(w, http.StatusBadRequest, "invalid_text_encoding", "Text files must use UTF-8.")
			return request, false
		}
		text = strings.TrimPrefix(string(data), "\ufeff")
	case ".xlsx":
		text, err = readExcelText(data)
	case ".docx":
		text, err = readWordText(data)
	case ".pptx":
		text, err = readPowerPointText(data)
	default:
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_file", "Unsupported file extension.")
		return request, false
	}
	if errors.Is(err, errFileTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", errFileTooLarge.Error())
		return request, false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_"+extension[1:], "Unable to read the Office file.")
		return request, false
	}
	if strings.TrimSpace(text) == "" {
		writeError(w, http.StatusBadRequest, "empty_file", "The file contains no text.")
		return request, false
	}
	request.Text = &text
	return request, true
}
