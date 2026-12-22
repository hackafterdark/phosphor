package proto

// PaginationInfo carries metadata about a paginated list response.
type PaginationInfo struct {
	Total   int  `json:"total"`
	Limit   int  `json:"limit"`
	Offset  int  `json:"offset"`
	Order   string `json:"order"`
	HasMore bool `json:"has_more"`
}

// MessagePage is the response envelope for paginated message lists.
type MessagePage struct {
	Messages   []Message       `json:"messages"`
	Pagination PaginationInfo  `json:"pagination"`
}