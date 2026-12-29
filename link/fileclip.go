package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// kindFiles is strictly local. Only basenames and regular file contents
// may cross the network. A network frame is never a list of local paths.
const (
	kindFiles     byte  = 3
	maxFileItems        = 256
	maxPathData         = 1 << 20
	maxBatchBytes int64 = 512 << 20
)

var errFileList = errors.New("一次可复制 1 到 256 个本地文件")

func fileClip(paths []string) (clip, error) {
	if len(paths) == 0 || len(paths) > maxFileItems {
		return clip{}, errFileList
	}
	for _, p := range paths {
		if !filepath.IsAbs(p) || !utf8.ValidString(p) || strings.IndexByte(p, 0) >= 0 || len(p) > maxPathData {
			return clip{}, errFileList
		}
	}
	data, err := json.Marshal(paths)
	if err != nil || len(data) > maxPathData {
		return clip{}, errFileList
	}
	return clip{kindFiles, data}, nil
}

func filePaths(v clip) ([]string, error) {
	var paths []string
	if v.Kind != kindFiles || len(v.Data) > maxPathData || !utf8.Valid(v.Data) || bytes.IndexByte(v.Data, 0) >= 0 || json.Unmarshal(v.Data, &paths) != nil {
		return nil, errFileList
	}
	if _, err := fileClip(paths); err != nil {
		return nil, err
	}
	return paths, nil
}
