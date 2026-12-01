/*
 * Copyright 2024 hopeio. All rights reserved.
 * Licensed under the MIT License that can be found in the LICENSE file.
 * @Created by jyb
 */

package mix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"reflect"
	"strings"
	"sync"

	iox "github.com/hopeio/gox/io"
	"github.com/hopeio/gox/kvstruct"
	httpx "github.com/hopeio/gox/net/http"
	stringsx "github.com/hopeio/gox/strings"
)

var (
	DefaultMemory int64 = 32 << 20
	Validate            = ValidateStruct
	commonTag           = "json"
	defaultTags         = []string{"path", "query", "header", "form", commonTag}
)

type Source interface {
	Path() kvstruct.Getter
	Query() kvstruct.ValuesGetter
	Header() kvstruct.ValuesGetter
	Body() (context.Context, string, io.ReadCloser)
}

type Field struct {
	Name  string
	Tags  []Tag
	Index int
	Field *reflect.StructField
}

type Tag struct {
	Key     string
	Value   string
	Options *kvstruct.Options
}

var cache = sync.Map{}

type Binder interface {
	Bind(r *http.Request, v any) error
}

type CommonBinder interface {
	Bind(r Source, v any) error
}

func BindTag(tag string) {
	commonTag = tag
	defaultTags[len(defaultTags)-1] = commonTag
}

func Bind(r *http.Request, v any) error {
	if b, ok := v.(Binder); ok {
		return b.Bind(r, v)
	}
	return CommonBind(RequestSource{r}, v)
}

// unhandle multipart form data currently
func CommonBind(s Source, v any) error {
	if b, ok := s.(CommonBinder); ok {
		err := b.Bind(s, v)
		if err != nil {
			return err
		}
		return Validate(v)
	}
	value := reflect.ValueOf(v).Elem()
	typ := value.Type()
	header := s.Header()
	var multipartFormSetter kvstruct.Setter
	ctx, contentType, body := s.Body()
	if body != nil {
		if strings.HasPrefix(contentType, httpx.ContentTypeForm) {
			data, err := io.ReadAll(body)
			if err != nil {
				return err
			}

			vs, err := url.ParseQuery(stringsx.FromBytes(data))
			if err != nil {
				return InvalidArgument.Wrap(err)
			}
			if recorder, ok := body.(httpx.RecordBodyer); ok {
				recorder.RecordBody(data, nil)
			}
			multipartFormSetter = kvstruct.KVsSource(vs)
		} else if strings.HasPrefix(contentType, httpx.ContentTypeMultipart) {
			mr, err := multipartReader(true, contentType, body)
			if err != nil {
				return InvalidArgument.Wrap(err)
			}
			multipartForm, err := mr.ReadForm(DefaultMemory)
			if err != nil {
				return InvalidArgument.Wrap(err)
			}
			multipartFormSetter = (*MultipartSource)(multipartForm)
		} else {
			var data []byte
			if raw, ok := body.(iox.RawByter); ok {
				data = raw.Raw()
			} else {
				var err error
				data, err = io.ReadAll(body)
				if err != nil {
					return fmt.Errorf("read body error: %w", err)
				}
			}
			if len(data) == 0 {
				// DELETE / PUT often carry only path parameters and no body, so
				// returning here is not an option: it would skip every path,
				// query and header binding below and the handler would never see
				// the id. (Historical bug: unliking, renaming and deleting a
				// collection folder all failed silently because of it.)
			} else {
				if err := DefaultUnmarshal(ctx, contentType, data, v); err != nil {
					return InvalidArgument.Wrap(err)
				}
				if recorder, ok := body.(httpx.RecordBodyer); ok {
					recorder.RecordBody(data, v)
				}
				return nil
			}
		}

	}

	pathSetter, querySetter, headerSetter := kvstruct.GetFunc(s.Path().Get), kvstruct.ValuesGetFunc(s.Query().Get), kvstruct.ValuesGetFunc(header.Get)
	commonSetter := kvstruct.Setters([]kvstruct.Setter{pathSetter, querySetter, headerSetter, multipartFormSetter})
	var err error
	if fields, ok := cache.Load(typ); ok {
		var isSet bool
		for _, field := range fields.([]Field) {
			var setter kvstruct.Setter
			for _, tag := range field.Tags {
				switch tag.Key {
				case "path":
					setter = pathSetter
				case "query":
					setter = querySetter
				case "header":
					setter = headerSetter
				case "form":
					setter = multipartFormSetter
				case commonTag:
					setter = commonSetter
				}
				if setter == nil {
					continue
				}
				isSet, err = setter.TrySet(value.Field(field.Index), field.Field, tag.Value, tag.Options)
				if err != nil {
					return err
				}
				if isSet {
					break
				}
			}
			if !isSet {
				setter = commonSetter
				isSet, err = setter.TrySet(value.Field(field.Index), field.Field, field.Name, nil)
				if err != nil {
					return err
				}
			}
		}
		return Validate(v)
	}
	var fields []Field
	for i := 0; i < value.NumField(); i++ {
		sf := typ.Field(i)
		if sf.PkgPath != "" && !sf.Anonymous { // unexported
			continue
		}
		var tag, tagValue string
		var isSet bool
		var setter kvstruct.Setter
		var tags []Tag
		for _, tag = range defaultTags {
			tagValue = sf.Tag.Get(tag)
			if tagValue != "" && tagValue != "-" {
				switch tag {
				case "path":
					setter = pathSetter
				case "query":
					setter = querySetter
				case "form":
					setter = multipartFormSetter
				case "header":
					setter = headerSetter
				case commonTag:
					setter = commonSetter
				}

				alias, options := kvstruct.ParseTag(tagValue)
				tags = append(tags, Tag{
					Key:     tag,
					Value:   alias,
					Options: options,
				})
				if setter == nil {
					continue
				}
				if !isSet {
					isSet, err = setter.TrySet(value.Field(i), &sf, alias, options)
					if err != nil {
						return err
					}
				}
			}
		}
		field := Field{
			Name:  stringsx.LowerCaseFirst(sf.Name),
			Tags:  tags,
			Index: i,
			Field: &sf,
		}

		if !isSet {
			setter = commonSetter
			isSet, err = setter.TrySet(value.Field(i), &sf, field.Name, nil)
			if err != nil {
				return err
			}
		}
		fields = append(fields, field)
	}
	cache.Store(typ, fields)
	return Validate(v)
}

func multipartReader(allowMixed bool, contentType string, body io.Reader) (*multipart.Reader, error) {
	if contentType == "" {
		return nil, http.ErrNotMultipart
	}
	if body == nil {
		return nil, errors.New("missing form body")
	}
	d, params, err := mime.ParseMediaType(contentType)
	if err != nil || !(d == "multipart/form-data" || allowMixed && d == "multipart/mixed") {
		return nil, http.ErrNotMultipart
	}
	boundary, ok := params["boundary"]
	if !ok {
		return nil, http.ErrMissingBoundary
	}
	return multipart.NewReader(body, boundary), nil
}

type RequestSource struct {
	*http.Request
}

func (s RequestSource) Path() kvstruct.Getter {
	return (*PathSource)(s.Request)
}

func (s RequestSource) Query() kvstruct.ValuesGetter {
	return parseQueryValues(s.URL.RawQuery)
}

// parseQueryValues has an allocation-light path for the common query shape
// that contains no percent escapes, plus signs or semicolons. In that case
// net/url.QueryUnescape is an identity operation, so the result is identical
// to url.ParseQuery while avoiding its intermediate []string split.
func parseQueryValues(raw string) kvstruct.KVsSource {
	if raw == "" {
		return kvstruct.KVsSource{}
	}
	if strings.ContainsAny(raw, "%;+") {
		values, _ := url.ParseQuery(raw)
		return kvstruct.KVsSource(values)
	}
	values := make(kvstruct.KVsSource, strings.Count(raw, "&")+1)
	for raw != "" {
		var part string
		if i := strings.IndexByte(raw, '&'); i >= 0 {
			part, raw = raw[:i], raw[i+1:]
		} else {
			part, raw = raw, ""
		}
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		values[key] = append(values[key], value)
	}
	return values
}

func (s RequestSource) Header() kvstruct.ValuesGetter {
	return (HeaderSource)(s.Request.Header)
}

func (s RequestSource) Body() (context.Context, string, io.ReadCloser) {
	if s.Method == http.MethodGet {
		return s.Context(), "", nil
	}
	contentType := s.Request.Header.Get(httpx.HeaderContentType)
	// form/multipart also needs the Body back, so that CommonBind can parse
	// it according to the Content-Type.
	return s.Context(), contentType, s.Request.Body
}

type HeaderSource map[string][]string

var _ kvstruct.ValuesGetter = HeaderSource(nil)

func (hs HeaderSource) Get(key string) ([]string, bool) {
	v, ok := hs[textproto.CanonicalMIMEHeaderKey(key)]
	for i := range v {
		v[i], _ = url.QueryUnescape(v[i])
	}
	return v, ok
}

type PathSource http.Request

var _ kvstruct.Getter = (*PathSource)(nil)

func (req *PathSource) Get(key string) (string, bool) {
	if req.Pattern == "" {
		return "", false
	}
	v := (*http.Request)(req).PathValue(key)
	return v, v != ""
}

type QuerySource map[string][]string

var _ kvstruct.Getter = (*PathSource)(nil)

func (req QuerySource) Get(key string) ([]string, bool) {
	v, ok := req[key]
	for i := range v {
		v[i], _ = url.QueryUnescape(v[i])
	}
	return v, ok
}

type MultipartSource multipart.Form

var _ kvstruct.Setter = (*MultipartSource)(nil)

// TrySet tries to set a value by the multipart request with the binding a form file
func (ms *MultipartSource) TrySet(value reflect.Value, field *reflect.StructField, key string, opt *kvstruct.Options) (isSet bool, err error) {
	if files := ms.File[key]; len(files) != 0 {
		return SetMultipartFrormFile(value, field, files)
	}

	return kvstruct.SetValueByValuesGetter(value, field, QuerySource(ms.Value), key, opt)
}

func SetMultipartFrormFile(value reflect.Value, field *reflect.StructField, files []*multipart.FileHeader) (isSet bool, err error) {
	if len(files) == 0 {
		return false, nil
	}
	switch value.Kind() {
	case reflect.Ptr:
		switch value.Interface().(type) {
		case *multipart.FileHeader:
			value.Set(reflect.ValueOf(files[0]))
			return true, nil
		}
	case reflect.Struct:
		switch value.Interface().(type) {
		case multipart.FileHeader:
			value.Set(reflect.ValueOf(files[0]).Elem())
			return true, nil
		}
	case reflect.Slice:
		slice := reflect.MakeSlice(value.Type(), len(files), len(files))
		isSet, err = setArrayOfMultipartFormFile(slice, field, files)
		if err != nil || !isSet {
			return isSet, err
		}
		value.Set(slice)
		return true, nil
	case reflect.Array:
		return setArrayOfMultipartFormFile(value, field, files)
	}
	return false, errors.New("unsupported field type for multipart.FileHeader")
}

func setArrayOfMultipartFormFile(value reflect.Value, field *reflect.StructField, files []*multipart.FileHeader) (isSet bool, err error) {
	if value.Len() != len(files) {
		return false, errors.New("unsupported len for []*multipart.FileHeader")
	}
	for i := range files {
		setted, err := SetMultipartFrormFile(value.Index(i), field, files[i:i+1])
		if err != nil || !setted {
			return setted, err
		}
	}
	return true, nil
}
