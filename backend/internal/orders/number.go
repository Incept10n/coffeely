package orders

import (
	"crypto/rand"
	"fmt"
)

// orderNumberLetters — заглавные латинские буквы без I и O. Номер заказа гость
// называет вслух на стойке, поэтому похожие на 1 и 0 символы убраны.
const orderNumberLetters = "ABCDEFGHJKLMNPQRSTUVWXYZ"

// newOrderNumber собирает номер из пар «буква-цифра»: pairs=2 — «K7M2» (LnLn,
// основной формат). Больше пар берётся, только когда четырёхсимвольное
// пространство (57 600 номеров) перестало давать свободные комбинации.
//
// Сквозной счётчик выдавал объём точки: по «№412» гость видел длину очереди и
// мог прикинуть выручку. Случайный номер эту информацию не отдаёт.
func newOrderNumber(pairs int) string {
	if pairs <= 0 {
		pairs = 2
	}
	raw := make([]byte, pairs*2)
	if _, err := rand.Read(raw); err != nil {
		// crypto/rand на поддерживаемых платформах не возвращает ошибок; если
		// всё-таки вернул, заказ без номера создавать нельзя.
		panic(fmt.Sprintf("orders: order number: %v", err))
	}
	out := make([]byte, 0, pairs*2)
	for i := 0; i < pairs; i++ {
		out = append(out,
			orderNumberLetters[int(raw[2*i])%len(orderNumberLetters)],
			'0'+raw[2*i+1]%10,
		)
	}
	return string(out)
}
