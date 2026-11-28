package pubsub_test

import (
	"context"
	"frag-aggra/internal/pubsub"
	"os"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

func TestConsumersShareQueueOneAtATime(t *testing.T) {
	dsn := os.Getenv("TEST_RABBITMQ_URL")
	if dsn == "" {
		t.Skip("set TEST_RABBITMQ_URL to run RabbitMQ integration tests")
	}
	newClient := func() *pubsub.RabbitMQClient {
		t.Helper()
		client, err := pubsub.New(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		return client
	}
	first, second := newClient(), newClient()
	queue, err := first.Channel.QueueDeclare("", false, true, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Channel.QueueDelete(queue.Name, false, false, false)
	consume := func(client *pubsub.RabbitMQClient) <-chan amqp.Delivery {
		t.Helper()
		msgs, err := client.ConsumeFromClient(queue.Name)
		if err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	receive := func(msgs <-chan amqp.Delivery, want string) amqp.Delivery {
		t.Helper()
		select {
		case msg, ok := <-msgs:
			if !ok || string(msg.Body) != want {
				t.Fatalf("delivery = %q, open=%t; want %q", msg.Body, ok, want)
			}
			return msg
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", want)
			return amqp.Delivery{}
		}
	}
	ack := func(msg amqp.Delivery) {
		t.Helper()
		if err := msg.Ack(false); err != nil {
			t.Fatal(err)
		}
	}
	// Queue the entire backlog before starting workers: the first must not hoard it.
	for _, post := range []string{"one", "two", "three"} {
		if err := first.Publish2JSON("", queue.Name, post, context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	firstMsgs := consume(first)
	one := receive(firstMsgs, `"one"`)
	secondMsgs := consume(second)
	two := receive(secondMsgs, `"two"`)
	select {
	case msg := <-firstMsgs:
		t.Fatalf("first worker received extra unacknowledged job: %s", msg.Body)
	case msg := <-secondMsgs:
		t.Fatalf("second worker received extra unacknowledged job: %s", msg.Body)
	case <-time.After(200 * time.Millisecond):
	}
	ack(one)
	three := receive(firstMsgs, `"three"`)
	ack(three)
	// An unfinished delivery returns to the queue when its worker disconnects.
	second.Close()
	redelivered := receive(firstMsgs, string(two.Body))
	if !redelivered.Redelivered {
		t.Fatal("unfinished job was not marked redelivered")
	}
	ack(redelivered)
}
