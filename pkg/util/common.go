package util

import (
	"context"
	cryptoRand "crypto/rand"
	"math/big"
	"math/rand"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"
)

func init() {
	rand.Seed(time.Now().UnixNano())
}

var (
	RandomVariantAll = []rune("1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	RandomLowerCases = []rune("1234567890abcdefghijklmnopqrstuvwxyz")
)

// RandStringRunes returns a random string
func RandStringRunes(n int) string {
	b := make([]rune, n)
	for i := range b {
		b[i] = RandomVariantAll[rand.Intn(len(RandomVariantAll))]
	}
	return string(b)
}

func RandStringRunesCrypto(n int) string {
	return RandString(n, RandomVariantAll)
}

// RandString returns random string in given length and variant. Fylvo: it uses crypto/rand,
// because it makes WebDAV and share link passwords.
func RandString(n int, variant []rune) string {
	b := make([]rune, n)
	for i := range b {
		num, err := cryptoRand.Int(cryptoRand.Reader, big.NewInt(int64(len(variant))))
		if err != nil {
			// fallback to math/rand on crypto failure
			b[i] = variant[rand.Intn(len(variant))]
		} else {
			b[i] = variant[num.Int64()]
		}
	}
	return string(b)
}

// IsInExtensionList returns whether the file extension is in the given list
func IsInExtensionList(extList []string, fileName string) bool {
	ext := Ext(fileName)
	// when there is no extension
	if len(ext) == 0 {
		return false
	}

	if ContainsString(extList, ext) {
		return true
	}

	return false
}

// IsInExtensionList returns whether the file extension is in the given list
func IsInExtensionListExt(extList []string, ext string) bool {
	// when there is no extension
	if len(ext) == 0 {
		return false
	}

	if ContainsString(extList, ext) {
		return true
	}

	return false
}

// ContainsString returns whether list contains the item
func ContainsString(s []string, e string) bool {
	for _, a := range s {
		if a == e {
			return true
		}
	}
	return false
}

// Replace runs batch replacement from a replace table
func Replace(table map[string]string, s string) string {
	for key, value := range table {
		s = strings.Replace(s, key, value, -1)
	}
	return s
}

// ReplaceMagicVar replaces magic variables in the string dynamically
func ReplaceMagicVar(rawString string, fsSeparator string, pathAvailable bool, blobAvailable bool,
	timeConst time.Time, userId int, originName string, originPath string, completeBlobPath string) string {
	re := regexp.MustCompile(`\{[^{}]+\}`)
	return re.ReplaceAllStringFunc(rawString, func(match string) string {
		switch match {
		case "{randomkey16}":
			return RandStringRunes(16)
		case "{randomkey8}":
			return RandStringRunes(8)
		case "{timestamp}":
			return strconv.FormatInt(timeConst.Unix(), 10)
		case "{timestamp_nano}":
			return strconv.FormatInt(timeConst.UnixNano(), 10)
		case "{randomnum2}":
			return strconv.Itoa(rand.Intn(2))
		case "{randomnum3}":
			return strconv.Itoa(rand.Intn(3))
		case "{randomnum4}":
			return strconv.Itoa(rand.Intn(4))
		case "{randomnum8}":
			return strconv.Itoa(rand.Intn(8))
		case "{uid}":
			return strconv.Itoa(userId)
		case "{datetime}":
			return timeConst.Format("20060102150405")
		case "{date}":
			return timeConst.Format("20060102")
		case "{year}":
			return timeConst.Format("2006")
		case "{month}":
			return timeConst.Format("01")
		case "{day}":
			return timeConst.Format("02")
		case "{hour}":
			return timeConst.Format("15")
		case "{minute}":
			return timeConst.Format("04")
		case "{second}":
			return timeConst.Format("05")
		case "{uuid}":
			return uuid.Must(uuid.NewV4()).String()
		case "{ext}":
			return filepath.Ext(originName)
		case "{originname}":
			return originName
		case "{originname_without_ext}":
			return strings.TrimSuffix(originName, filepath.Ext(originName))
		case "{path}":
			if pathAvailable {
				return originPath + fsSeparator
			}
			return match
		case "{blob_name}":
			if blobAvailable {
				return filepath.Base(completeBlobPath)
			}
			return match
		case "{blob_name_without_ext}":
			if blobAvailable {
				return strings.TrimSuffix(filepath.Base(completeBlobPath), filepath.Ext(completeBlobPath))
			}
			return match
		case "{blob_path}":
			if blobAvailable {
				return path.Dir(completeBlobPath) + fsSeparator
			}
			return match
		default:
			return match
		}
	})
}

// WithValue inject key-value pair into request context.
func WithValue(c *gin.Context, key any, value any) {
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), key, value))
}

func ToPtr[T any](v T) *T {
	return &v
}
