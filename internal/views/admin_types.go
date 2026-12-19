package views

import "devmanuals/internal/models"

// AdminDashboardData holds data for GET /admin.
type AdminDashboardData struct {
	Stats        models.AdminDashboardStats
	RecentOrders []models.AdminOrderRow
}

// AdminBooksData holds data for GET /admin/books.
type AdminBooksData struct {
	Rows   []models.AdminProductRow
	Notice string
	Error  string
}

// AdminBookFormData holds data for GET/POST /admin/books/new and /admin/books/{id}/edit.
type AdminBookFormData struct {
	IsNew         bool
	Product       models.Product
	AllBooks      []models.Product
	SelectedBooks map[string]bool
	PDFExists     bool
	OrderCount    int
	Notice        string
	ErrorMsg      string
}

// AdminOrdersData holds data for GET /admin/orders.
type AdminOrdersData struct {
	Orders       []models.AdminOrderRow
	StatusFilter string
	Notice       string
	Error        string
}

func adminOrderStatusClass(status string) string {
	switch status {
	case models.OrderStatusPaid:
		return "bg-emerald-50 text-emerald-700 border-emerald-200"
	case models.OrderStatusPending:
		return "bg-amber-50 text-amber-800 border-amber-200"
	case models.OrderStatusFailed:
		return "bg-red-50 text-red-700 border-red-200"
	default:
		return "bg-slate-100 text-slate-700 border-slate-200"
	}
}

func adminNavClass(active string, current string) string {
	if active == current {
		return "flex items-center gap-2.5 px-3.5 py-2.5 rounded-lg bg-[#7EE7C6] text-[#0D1B2A] font-semibold text-sm transition-colors"
	}
	return "flex items-center gap-2.5 px-3.5 py-2.5 rounded-lg text-slate-300 hover:text-white hover:bg-white/[0.07] font-medium text-sm transition-colors"
}

func pageCountInputVal(pc *int) string {
	if pc == nil || *pc <= 0 {
		return ""
	}
	return intToString(*pc)
}

func intToString(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}
