// Демонстрация state.ydb через Dapr: обычный KV, optimistic concurrency
// (ETag) и TTL. Приложение не знает про YDB — только Dapr API на localhost.
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	dapr "github.com/dapr/go-sdk/client"
)

const store = "ydb-state" // metadata.name из components/ydb.yaml

func main() {
	ctx := context.Background()

	cl, err := dapr.NewClient() // gRPC к сайдкару, порт из DAPR_GRPC_PORT (по умолчанию 50001)
	check(err)
	defer cl.Close()

	// 1. Обычный KV: пишем и читаем.
	check(cl.SaveState(ctx, store, "user:42", []byte(`{"name":"Alice","visits":1}`), nil))
	item, err := cl.GetState(ctx, store, "user:42", nil)
	check(err)
	fmt.Printf("1) get user:42 -> %s (etag %s)\n", item.Value, item.Etag)

	// 2. Compare-and-set: перезапись с актуальным ETag проходит...
	check(cl.SaveStateWithETag(ctx, store, "user:42", []byte(`{"name":"Alice","visits":2}`), item.Etag, nil))
	fresh, err := cl.GetState(ctx, store, "user:42", nil)
	check(err)
	fmt.Printf("2) CAS с ETag %s -> ok, новый etag %s\n", item.Etag, fresh.Etag)

	// 3. ...а со старым (уже неактуальным) — отклоняется.
	err = cl.SaveStateWithETag(ctx, store, "user:42", []byte(`{"name":"Mallory"}`), item.Etag, nil)
	fmt.Printf("3) CAS со старым ETag -> ошибка (ожидаемо): %v\n", err)

	// 4. TTL: ключ живёт 2 секунды, стор возвращает время истечения.
	check(cl.SaveState(ctx, store, "session:tmp", []byte(`"one-time"`),
		map[string]string{"ttlInSeconds": "2"}))
	tmp, err := cl.GetState(ctx, store, "session:tmp", nil)
	check(err)
	fmt.Printf("4) session:tmp истекает в %s\n", tmp.Metadata["ttlExpireTime"])

	time.Sleep(2500 * time.Millisecond)
	gone, err := cl.GetState(ctx, store, "session:tmp", nil)
	check(err)
	fmt.Printf("   через 2.5с value=%q — ключа больше нет\n", gone.Value)

	// 5. Убираем за собой и оставляем привет для C#-примера.
	check(cl.DeleteState(ctx, store, "user:42", nil))
	check(cl.SaveState(ctx, store, "shared:greeting",
		[]byte(`{"lang":"go","message":"Привет из Go!"}`), nil))
	fmt.Println("5) записан shared:greeting — теперь запустите пример на C#")
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
