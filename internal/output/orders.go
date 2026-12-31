package output

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

func WriteOrders(w io.Writer, format Format, orders []domain.Order) error {
	orders = ForTable(format, orders)
	return writeOrderList(w, format, i18n.T("output.orders.pending.title"), i18n.T("output.orders.pending.empty"), orders)
}

func WriteCompletedOrders(w io.Writer, format Format, orders []domain.Order) error {
	orders = ForTable(format, orders)
	return writeOrderList(w, format, i18n.T("output.orders.completed.title"), i18n.T("output.orders.completed.empty"), orders)
}

func WriteOrder(w io.Writer, format Format, order domain.Order) error {
	order = ForTable(format, order)
	switch format {
	case FormatJSON:
		return writeJSON(w, order)
	case FormatCSV:
		writer := csv.NewWriter(w)
		if err := writer.Write([]string{"id", "resolved_from_id", "symbol", "name", "market", "side", "status", "quantity", "filled_quantity", "price", "average_execution_price", "order_date", "submitted_at"}); err != nil {
			return err
		}
		submittedAt := ""
		if order.SubmittedAt != nil {
			submittedAt = order.SubmittedAt.Format("2006-01-02T15:04:05Z07:00")
		}
		if err := writer.Write([]string{
			order.ID,
			order.ResolvedFromID,
			order.Symbol,
			order.Name,
			order.Market,
			order.Side,
			order.Status,
			strconv.FormatFloat(order.Quantity, 'f', -1, 64),
			strconv.FormatFloat(order.FilledQuantity, 'f', -1, 64),
			strconv.FormatFloat(order.Price, 'f', -1, 64),
			strconv.FormatFloat(order.AverageExecutionPrice, 'f', -1, 64),
			order.OrderDate,
			submittedAt,
		}); err != nil {
			return err
		}
		writer.Flush()
		return writer.Error()
	case FormatTable:
		if _, err := fmt.Fprintf(w, i18n.T("output.order.orderId"), order.ID); err != nil {
			return err
		}
		if order.ResolvedFromID != "" {
			if _, err := fmt.Fprintf(w, i18n.T("output.order.resolvedFrom"), order.ResolvedFromID); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.order.symbol"), order.Symbol); err != nil {
			return err
		}
		if order.Name != "" {
			if _, err := fmt.Fprintf(w, i18n.T("output.order.name"), order.Name); err != nil {
				return err
			}
		}
		if order.Market != "" {
			if _, err := fmt.Fprintf(w, i18n.T("output.order.market"), order.Market); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.order.sideStatus"), order.Side, order.Status); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.order.quantity"), strconv.FormatFloat(order.Quantity, 'f', -1, 64)); err != nil {
			return err
		}
		if order.FilledQuantity > 0 {
			if _, err := fmt.Fprintf(w, i18n.T("output.order.filledQuantity"), strconv.FormatFloat(order.FilledQuantity, 'f', -1, 64)); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.order.price"), strconv.FormatFloat(order.Price, 'f', -1, 64)); err != nil {
			return err
		}
		if order.AverageExecutionPrice > 0 {
			if _, err := fmt.Fprintf(w, i18n.T("output.order.avgExecutionPrice"), strconv.FormatFloat(order.AverageExecutionPrice, 'f', -1, 64)); err != nil {
				return err
			}
		}
		if order.OrderDate != "" {
			if _, err := fmt.Fprintf(w, i18n.T("output.order.orderDate"), order.OrderDate); err != nil {
				return err
			}
		}
		if order.SubmittedAt != nil {
			if _, err := fmt.Fprintf(w, i18n.T("output.order.submittedAt"), order.SubmittedAt.Format("2006-01-02 15:04:05Z07:00")); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func writeOrderList(w io.Writer, format Format, title, emptyMessage string, orders []domain.Order) error {
	switch format {
	case FormatJSON:
		return writeJSON(w, orders)
	case FormatCSV:
		writer := csv.NewWriter(w)
		if err := writer.Write([]string{"id", "symbol", "name", "market", "side", "status", "quantity", "filled_quantity", "price", "average_execution_price", "order_date", "submitted_at"}); err != nil {
			return err
		}
		for _, order := range orders {
			submittedAt := ""
			if order.SubmittedAt != nil {
				submittedAt = order.SubmittedAt.Format("2006-01-02T15:04:05Z07:00")
			}
			if err := writer.Write([]string{
				order.ID,
				order.Symbol,
				order.Name,
				order.Market,
				order.Side,
				order.Status,
				strconv.FormatFloat(order.Quantity, 'f', -1, 64),
				strconv.FormatFloat(order.FilledQuantity, 'f', -1, 64),
				strconv.FormatFloat(order.Price, 'f', -1, 64),
				strconv.FormatFloat(order.AverageExecutionPrice, 'f', -1, 64),
				order.OrderDate,
				submittedAt,
			}); err != nil {
				return err
			}
		}
		writer.Flush()
		return writer.Error()
	case FormatTable:
		if len(orders) == 0 {
			_, err := fmt.Fprintln(w, emptyMessage)
			return err
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.orders.count"), title, len(orders)); err != nil {
			return err
		}
		headers := []string{
			i18n.T("output.orders.header.symbol"),
			i18n.T("output.orders.header.side"),
			i18n.T("output.orders.header.status"),
			i18n.T("output.orders.header.quantity"),
			i18n.T("output.orders.header.filled"),
			i18n.T("output.orders.header.price"),
			i18n.T("output.orders.header.orderId"),
		}
		var rows [][]string
		for _, order := range orders {
			rows = append(rows, []string{
				order.Symbol,
				order.Side,
				order.Status,
				formatQty(order.Quantity),
				formatQty(order.FilledQuantity),
				formatKRW(order.Price),
				order.ID,
			})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteOfficialOrders renders one page of the official order list. Statuses stay
// verbatim: they have no verified mapping to the web session's labels.
func WriteOfficialOrders(w io.Writer, format Format, page domain.OrderList) error {
	page = ForTable(format, page)
	switch format {
	case FormatJSON:
		return writeJSON(w, page)
	case FormatCSV:
		rows := make([][]string, 0, len(page.Orders))
		for _, o := range page.Orders {
			submittedAt := ""
			if o.SubmittedAt != nil {
				submittedAt = o.SubmittedAt.Format("2006-01-02T15:04:05Z07:00")
			}
			rows = append(rows, []string{
				o.ID, o.Symbol, o.Side, o.Status, formatFloat(o.Quantity), formatFloat(o.FilledQuantity),
				formatFloat(o.Price), formatFloat(o.AverageExecutionPrice), o.Currency, o.OrderDate, submittedAt,
			})
		}
		return writeCSV(w, []string{
			"id", "symbol", "side", "status", "quantity", "filled_quantity",
			"price", "average_execution_price", "currency", "order_date", "submitted_at",
		}, rows)
	case FormatTable:
		return writeOfficialOrdersTable(w, page)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func writeOfficialOrdersTable(w io.Writer, page domain.OrderList) error {
	if len(page.Orders) == 0 {
		if _, err := fmt.Fprint(w, i18n.T("output.officialOrders.empty")); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(w, i18n.T("output.orders.count"), i18n.T("output.officialOrders.title"), len(page.Orders)); err != nil {
			return err
		}
		headers := []string{
			i18n.T("output.officialOrders.header.date"),
			i18n.T("output.orders.header.symbol"),
			i18n.T("output.orders.header.side"),
			i18n.T("output.orders.header.status"),
			i18n.T("output.orders.header.quantity"),
			i18n.T("output.orders.header.filled"),
			i18n.T("output.orders.header.price"),
			i18n.T("output.officialOrders.header.averagePrice"),
			i18n.T("output.ledger.header.currency"),
			i18n.T("output.orders.header.orderId"),
		}
		rows := make([][]string, 0, len(page.Orders))
		for _, o := range page.Orders {
			rows = append(rows, []string{
				o.OrderDate, o.Symbol, o.Side, o.Status, formatQty(o.Quantity), formatQty(o.FilledQuantity),
				orderPrice(o.Price), orderPrice(o.AverageExecutionPrice), o.Currency, o.ID,
			})
		}
		if err := renderTable(w, headers, rows,
			AlignLeft, AlignLeft, AlignLeft, AlignLeft, AlignRight,
			AlignRight, AlignRight, AlignRight, AlignLeft, AlignLeft,
		); err != nil {
			return err
		}
	}
	if page.HasNext {
		if _, err := fmt.Fprint(w, i18n.Tf("output.ledger.next", page.NextCursor)); err != nil {
			return err
		}
	}
	_, err := fmt.Fprint(w, i18n.T("output.officialOrders.scope"))
	return err
}

// orderPrice shows a price as sent (US prices can have four decimals); the API
// sends none for market orders and unfilled averages.
func orderPrice(v float64) string {
	if v == 0 {
		return "-"
	}
	return formatFloat(v)
}
