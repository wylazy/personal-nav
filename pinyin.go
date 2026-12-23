package main

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"unicode"
)

var pinyinTable []uint16

func init() {
	raw, err := base64.StdEncoding.DecodeString(pinyinTableBase64)
	if err != nil {
		return
	}
	pinyinTable = make([]uint16, len(raw)/2)
	for i := range pinyinTable {
		pinyinTable[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
}

func runePinyin(r rune) string {
	if r < 0x4e00 || r > 0x9fff || int(r-0x4e00) >= len(pinyinTable) {
		return ""
	}
	index := pinyinTable[r-0x4e00]
	if index == 0 || int(index) > len(pinyinSyllables) {
		return ""
	}
	return pinyinSyllables[index-1]
}

// pinyinSearchText returns full pinyin and initials for Chinese text,
// e.g. 网盘 -> "wangpan wp". Non-Chinese letters/digits pass through.
func pinyinSearchText(text string) string {
	var full, initials strings.Builder
	for _, r := range text {
		if syllable := runePinyin(r); syllable != "" {
			full.WriteString(syllable)
			initials.WriteByte(syllable[0])
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			lower := unicode.ToLower(r)
			full.WriteRune(lower)
			initials.WriteRune(lower)
		}
	}
	if full.Len() == 0 {
		return ""
	}
	return full.String() + " " + initials.String()
}

func withPinyin(text string) string {
	if extra := pinyinSearchText(text); extra != "" {
		return text + " " + extra
	}
	return text
}

func searchTextWithPinyin(fields []string) string {
	parts := make([]string, 0, len(fields)*2)
	for _, field := range fields {
		if field == "" {
			continue
		}
		parts = append(parts, field)
		if extra := pinyinSearchText(field); extra != "" {
			parts = append(parts, extra)
		}
	}
	return strings.Join(parts, " ")
}
