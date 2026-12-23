package service

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/xuri/excelize/v2"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

const xlsxColumnWidth = 25

func newRecordReader(r io.Reader) (*csv.Reader, error) {
	br := bufio.NewReader(r)

	head, err := br.Peek(len(utf8BOM))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	if bytes.Equal(head, utf8BOM) {
		if _, err := br.Discard(len(utf8BOM)); err != nil {
			return nil, err
		}
	}

	reader := csv.NewReader(br)
	reader.FieldsPerRecord = -1

	return reader, nil
}

func writeSeparatedCSV(r io.Reader, separator string, w io.Writer) error {
	reader, err := newRecordReader(r)
	if err != nil {
		return err
	}

	bw := bufio.NewWriter(w)

	if _, err := bw.Write(utf8BOM); err != nil {
		return err
	}

	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read export record: %w", err)
		}

		if _, err := bw.WriteString(strings.Join(record, separator) + "\n"); err != nil {
			return err
		}
	}

	return bw.Flush()
}

func writeXLSX(r io.Reader, w io.Writer) error {
	reader, err := newRecordReader(r)
	if err != nil {
		return err
	}

	f := excelize.NewFile()
	defer f.Close()

	sw, err := f.NewStreamWriter(f.GetSheetName(0))
	if err != nil {
		return fmt.Errorf("create xlsx stream writer: %w", err)
	}

	headerStyle, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		return fmt.Errorf("create xlsx header style: %w", err)
	}

	for rowNum := 1; ; rowNum++ {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read export record: %w", err)
		}

		if rowNum == 1 {
			if err := sw.SetColWidth(1, max(len(record), 1), xlsxColumnWidth); err != nil {
				return fmt.Errorf("set xlsx column width: %w", err)
			}
		}

		row := make([]any, len(record))
		for i, v := range record {
			if rowNum == 1 {
				row[i] = excelize.Cell{StyleID: headerStyle, Value: v}
			} else {
				row[i] = v
			}
		}

		cell, err := excelize.CoordinatesToCellName(1, rowNum)
		if err != nil {
			return fmt.Errorf("xlsx cell name: %w", err)
		}

		if err := sw.SetRow(cell, row); err != nil {
			return fmt.Errorf("write xlsx row: %w", err)
		}
	}

	if err := sw.Flush(); err != nil {
		return fmt.Errorf("flush xlsx: %w", err)
	}

	return f.Write(w)
}
