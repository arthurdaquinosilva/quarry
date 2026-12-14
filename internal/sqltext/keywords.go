package sqltext

import "strings"

// keywordList holds the words highlighted as keywords and offered by
// completion: the common core of the three dialects, plus their usual
// extras. It is not a dialect's reserved-word list; it is what reads as SQL.
const keywordList = `
ADD ALL ALTER ANALYZE AND ANY AS ASC BEGIN BETWEEN BY CASCADE CASE CAST CHECK COLLATE COLUMN COMMIT
CONSTRAINT CREATE CROSS CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP DATABASE DEFAULT DELETE DESC
DISTINCT DO DROP ELSE END ESCAPE EXCEPT EXISTS EXPLAIN FALSE FETCH FILTER FIRST FOR FOREIGN FROM FULL
FUNCTION GRANT GROUP HAVING IF ILIKE IN INDEX INNER INSERT INTERSECT INTERVAL INTO IS JOIN KEY LAST
LATERAL LEFT LIKE LIMIT MATERIALIZED NATURAL NOT NULL NULLS OFFSET ON OR ORDER OUTER OVER PARTITION
PRIMARY PROCEDURE RECURSIVE REFERENCES RETURNING REVOKE RIGHT ROLLBACK ROW ROWS SCHEMA SELECT SET
SHOW TABLE TEMP TEMPORARY THEN TO TRIGGER TRUE TRUNCATE UNION UNIQUE UPDATE USING VACUUM VALUES VIEW
WHEN WHERE WINDOW WITH WITHOUT VERBOSE BUFFERS REPLACE PRAGMA DESCRIBE USE SAVEPOINT RELEASE CONFLICT
`

// Keywords is keywordList as a set.
var Keywords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(keywordList) {
		m[w] = true
	}
	return m
}()

// IsKeyword reports whether a Word token reads as a keyword.
func IsKeyword(t Token) bool { return t.Kind == Word && Keywords[t.Upper()] }
