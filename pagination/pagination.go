package pagination

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	DefaultLimit     = 50
	DefaultPage      = 1
	DefaultSort      = "updated_at desc"
	MaxLimit         = 100
	DefaultSortField = "updated_at"
	CacheTTL         = 24 * time.Hour
)

const (
	OperatorEquals            = "="
	OperatorNotEquals         = "!="
	OperatorLike              = "LIKE"
	OperatorIn                = "IN"
	OperatorGreaterThan       = ">"
	OperatorLessThan          = "<"
	OperatorGreaterThanEquals = ">="
	OperatorLessThanEquals    = "<="
)

var (
	ErrInvalidLimit     = errors.New("invalid limit parameter")
	ErrInvalidPage      = errors.New("invalid page parameter")
	ErrInvalidSortField = errors.New("invalid sort field")
)

var ValidSortFields = []string{
	"created_at",
	"updated_at",
	"tier",
}

type condition struct {
	query string
	args  []any
	raw   bool
}

type QueryFilter struct {
	Field    string
	Operator string
	Value    any
}

type QueryParams struct {
	Filters    []QueryFilter
	Search     *SearchParams
	Preloads   []string
	Joins      []string
	GroupBy    string
	Having     string
	Additional map[string]any
}

type SearchParams struct {
	Fields []string
	Term   string
}

type PaginationRequest struct {
	Limit   int         `json:"limit" form:"limit"`
	Page    int         `json:"page" form:"page"`
	Sort    string      `json:"sort" form:"sort"`
	BaseURL string      `json:"-"`
	Query   QueryParams `json:"-"`
}

type PaginationResponse[T any] struct {
	Limit      int     `json:"limit"`
	Page       int     `json:"page"`
	Sort       string  `json:"sort"`
	TotalRows  int64   `json:"total_rows"`
	TotalPages int     `json:"total_pages"`
	NextURL    *string `json:"next_url,omitempty"`
	PrevURL    *string `json:"prev_url,omitempty"`
	Data       []T     `json:"data"`
}

func validateSortField(sort string) bool {
	if sort == "" {
		return true
	}

	parts := strings.Fields(sort)
	if len(parts) == 0 {
		return false
	}

	field := strings.ToLower(parts[0])
	return slices.Contains(ValidSortFields, field)
}

type QueryBuilder struct {
	db         *gorm.DB
	params     QueryParams
	baseQuery  *gorm.DB
	conditions []condition
}

func NewQueryBuilder(db *gorm.DB) *QueryBuilder {
	return &QueryBuilder{
		db:        db,
		baseQuery: db,
		params:    QueryParams{Additional: make(map[string]any)},
	}
}

func generatePageURL(baseURL string, page, limit int, sort string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}

	q := u.Query()
	q.Set("page", strconv.Itoa(page))
	q.Set("limit", strconv.Itoa(limit))
	if sort != DefaultSort {
		q.Set("sort", sort)
	}
	u.RawQuery = q.Encode()

	return u.String()
}

func (qb *QueryBuilder) Where(query string, args ...any) *QueryBuilder {
	qb.conditions = append(qb.conditions, condition{
		query: query,
		args:  args,
		raw:   true,
	})
	return qb
}

func (qb *QueryBuilder) WithFilter(field, operator string, value any) *QueryBuilder {
	qb.params.Filters = append(qb.params.Filters, QueryFilter{
		Field:    field,
		Operator: operator,
		Value:    value,
	})
	return qb
}

func (qb *QueryBuilder) WithSearch(fields []string, term string) *QueryBuilder {
	if term != "" {
		qb.params.Search = &SearchParams{
			Fields: fields,
			Term:   term,
		}
	}
	return qb
}

func (qb *QueryBuilder) WithPreload(preload string) *QueryBuilder {
	qb.params.Preloads = append(qb.params.Preloads, preload)
	return qb
}

func (qb *QueryBuilder) WithJoin(join string) *QueryBuilder {
	qb.params.Joins = append(qb.params.Joins, join)
	return qb
}

func (qb *QueryBuilder) WithGroupBy(groupBy string) *QueryBuilder {
	qb.params.GroupBy = groupBy
	return qb
}

func (qb *QueryBuilder) WithHaving(having string) *QueryBuilder {
	qb.params.Having = having
	return qb
}

func (qb *QueryBuilder) WithAdditional(key string, value any) *QueryBuilder {
	qb.params.Additional[key] = value
	return qb
}

func (qb *QueryBuilder) Build() *gorm.DB {
	query := qb.baseQuery

	for _, cond := range qb.conditions {
		if cond.raw {
			query = query.Where(cond.query, cond.args...)
		}
	}

	for _, join := range qb.params.Joins {
		query = query.Joins(join)
	}

	for _, filter := range qb.params.Filters {
		isIDField := strings.Contains(strings.ToLower(filter.Field), "id")

		switch v := filter.Value.(type) {
		case bool, int, int32, int64, uint, uint32, uint64, float32, float64:
			query = query.
				Where(fmt.Sprintf("%s %s ?", filter.Field, filter.Operator), v)
		default:
			if isIDField {
				query = query.
					Where(fmt.Sprintf("%s %s ?", filter.Field, filter.Operator),
						filter.Value)
			} else {
				switch filter.Operator {
				case "=":
					query = query.
						Where("LOWER("+filter.Field+") = LOWER(?)", filter.Value)
				case "!=":
					query = query.
						Where("LOWER("+filter.Field+") != LOWER(?)", filter.Value)
				case "LIKE":
					query = query.
						Where("LOWER("+filter.Field+") LIKE LOWER(?)",
							fmt.Sprintf("%%%v%%", filter.Value))
				case "IN":
					query = query.
						Where(fmt.Sprintf("%s IN ?", filter.Field), filter.Value)
				}
			}
		}
	}

	if qb.params.Search != nil && qb.params.Search.Term != "" {
		var searchConditions []string
		var searchValues []any

		for _, field := range qb.params.Search.Fields {
			searchConditions = append(
				searchConditions, fmt.Sprintf("LOWER(%s) LIKE LOWER(?)", field))
			searchValues = append(
				searchValues, fmt.Sprintf("%%%s%%", qb.params.Search.Term))
		}

		query = query.Where(
			strings.Join(searchConditions, " OR "),
			searchValues...,
		)
	}

	for _, preload := range qb.params.Preloads {
		query = query.Preload(preload)
	}

	if qb.params.GroupBy != "" {
		query = query.Group(qb.params.GroupBy)
	}

	if qb.params.Having != "" {
		query = query.Having(qb.params.Having)
	}

	for key, value := range qb.params.Additional {
		query = query.Where(key, value)
	}

	return query
}

func GetPaginationParams(ctx *gin.Context) (*PaginationRequest, error) {
	// Construct base URL for Gin
	scheme := "http"
	if ctx.Request.TLS != nil {
		scheme = "https"
	}
	if forwardedProto := ctx.GetHeader("X-Forwarded-Proto"); forwardedProto != "" {
		scheme = forwardedProto
	}

	baseURL := fmt.Sprintf(
		"%s://%s%s",
		scheme,
		ctx.Request.Host,
		ctx.Request.URL.Path,
	)

	p := &PaginationRequest{
		Limit:   DefaultLimit,
		Page:    DefaultPage,
		Sort:    DefaultSort,
		BaseURL: baseURL,
		Query: QueryParams{
			Additional: make(map[string]any),
		},
	}

	if limitStr := ctx.Query("limit"); limitStr != "" {
		limit, err := strconv.Atoi(limitStr)
		if err != nil || limit < 1 {
			return nil, ErrInvalidLimit
		}
		if limit > MaxLimit {
			limit = MaxLimit
		}
		p.Limit = limit
	}

	if pageStr := ctx.Query("page"); pageStr != "" {
		page, err := strconv.Atoi(pageStr)
		if err != nil || page < 1 {
			return nil, ErrInvalidPage
		}
		p.Page = page
	}

	if sort := ctx.Query("sort"); sort != "" {
		if !validateSortField(sort) {
			return nil, ErrInvalidSortField
		}
		p.Sort = sort
	}

	return p, nil
}

func Paginate[T any](value *[]T, req *PaginationRequest, query *gorm.DB) (*PaginationResponse[T], error) {
	var totalRows int64
	response := &PaginationResponse[T]{
		Limit: req.Limit,
		Page:  req.Page,
		Sort:  req.Sort,
	}

	countQuery := query.Session(&gorm.Session{})
	if err := countQuery.Model(value).Count(&totalRows).Error; err != nil {
		return nil, err
	}

	response.TotalRows = totalRows
	response.TotalPages = int(math.Ceil(float64(totalRows) / float64(req.Limit)))

	if req.Page < response.TotalPages {
		nextURL := generatePageURL(req.BaseURL, req.Page+1, req.Limit, req.Sort)
		response.NextURL = &nextURL
	}

	if req.Page > 1 {
		prevURL := generatePageURL(req.BaseURL, req.Page-1, req.Limit, req.Sort)
		response.PrevURL = &prevURL
	}

	if req.Page > response.TotalPages && totalRows > 0 {
		return response, nil
	}

	offset := (req.Page - 1) * req.Limit

	err := query.
		Order(req.Sort).
		Limit(req.Limit).
		Offset(offset).
		Find(value).Error
	if err != nil {
		return nil, err
	}

	response.Data = *value
	return response, nil
}