package store

import "time"

type RecentWindow struct {
	Total         int
	Successful    int
	FailedUsers   int
	UsualRate     float64
	HasUsualRate  bool
	TopError      string
	TopErrorCount int
}

func (w RecentWindow) Rate() float64 {
	if w.Total == 0 {
		return 0
	}
	return float64(w.Successful) * 100 / float64(w.Total)
}

const usualSample = 500

func (s *Store) GetRecentWindow(platform string, since time.Time, size int) (RecentWindow, error) {
	var w RecentWindow
	var rows []Download
	err := s.db.Where("platform = ? AND timestamp >= ?", platform, since.UTC().Format(isoLayout)).
		Order("id desc").Limit(size).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return w, err
	}

	failedUsers := map[uint]bool{}
	var failedURLs []string
	for _, d := range rows {
		w.Total++
		if d.Success {
			w.Successful++
			continue
		}
		failedUsers[d.UserID] = true
		failedURLs = append(failedURLs, d.URL)
	}
	w.FailedUsers = len(failedUsers)

	oldest := rows[len(rows)-1]
	var usual struct {
		Total int
		Rate  float64
	}
	err = s.db.Raw(`
		SELECT COUNT(*) AS total, COALESCE(AVG(success) * 100.0, 0) AS rate
		FROM (SELECT success FROM downloads WHERE platform = ? AND id < ? ORDER BY id DESC LIMIT ?)
	`, platform, oldest.ID, usualSample).Scan(&usual).Error
	if err != nil {
		return w, err
	}
	w.UsualRate, w.HasUsualRate = usual.Rate, usual.Total >= size

	if len(failedURLs) == 0 {
		return w, nil
	}
	var top struct {
		ErrorMessage string
		Count        int
	}
	err = s.db.Raw(`
		SELECT error_message, COUNT(*) AS count
		FROM errors
		WHERE original_message IN ? AND timestamp >= ?
		GROUP BY error_message
		ORDER BY count DESC
		LIMIT 1
	`, failedURLs, since.UTC().Format(isoLayout)).Scan(&top).Error
	w.TopError, w.TopErrorCount = top.ErrorMessage, top.Count
	return w, err
}
